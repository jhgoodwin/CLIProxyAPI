// Package modelcatalogsync owns private, last-good provider inventory snapshots.
// It never serves HTTP or creates inference operations.
package modelcatalogsync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelsource"
)

const maxBytes = 8 << 20
const cadence = 3 * time.Hour

// Route is private configuration. It must never be serialized or logged.
type Route struct {
	ID, Kind, BaseURL, CacheDir string
	TransportIdentity           string
	Headers                     http.Header
	Client                      *http.Client
	// Owner is an opaque immutable lifecycle snapshot, excluded from route identity.
	Owner any
}

type Snapshot struct {
	Models       []modelsource.Model `json:"models"`
	FetchedAt    time.Time           `json:"fetched_at"`
	Revision     string              `json:"revision"`
	ETag         string              `json:"etag,omitempty"`
	LastModified string              `json:"last_modified,omitempty"`
	Stale        bool                `json:"-"`
}

type worker struct {
	key      string
	route    Route
	cancel   context.CancelFunc
	snapshot *Snapshot
}

type Manager struct {
	mu      sync.Mutex
	workers map[string]*worker
	slots   chan struct{}
	now     func() time.Time
}

func New() *Manager {
	return &Manager{workers: make(map[string]*worker), slots: make(chan struct{}, 2), now: time.Now}
}

func routeKey(route Route) string {
	// A changed credential, workspace, endpoint, adapter, or private cache location
	// must not inherit another account's inventory or conditional validators.
	b, _ := json.Marshal(struct {
		Kind, URL, Cache, Transport string
		Headers                     http.Header
	}{route.Kind, route.BaseURL, route.CacheDir, route.TransportIdentity, route.Headers})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Ensure starts at most one serialized refresh per account configuration. onChange
// runs outside locks; its caller must fence publication against config/auth changes.
func (m *Manager) Ensure(ctx context.Context, route Route, onChange func()) *Snapshot {
	key := routeKey(route)
	m.mu.Lock()
	if old := m.workers[route.ID]; old != nil && old.key == key {
		result := clone(old.snapshot, m.now())
		m.mu.Unlock()
		return result
	}
	if old := m.workers[route.ID]; old != nil {
		old.cancel()
	}
	child, cancel := context.WithCancel(ctx)
	w := &worker{key: key, route: route, cancel: cancel}
	w.snapshot = readCache(route, key, m.now())
	m.workers[route.ID] = w
	result := clone(w.snapshot, m.now())
	m.mu.Unlock()
	go m.run(child, route, w, onChange)
	return result
}

// Reconcile cancels removed or changed routes without restarting unchanged
// workers, preserving their polling cadence and failure backoff. resolve must be
// pure and must not re-enter this manager.
func (m *Manager) Reconcile(resolve func(Route) (Route, bool)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, w := range m.workers {
		route, ok := resolve(w.route)
		if !ok || routeKey(route) != w.key {
			w.cancel()
			delete(m.workers, id)
		}
	}
}

// Clear cancels all readers before configuration or auth ownership changes.
func (m *Manager) Clear() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, w := range m.workers {
		w.cancel()
		delete(m.workers, id)
	}
}

func (m *Manager) Remove(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if w := m.workers[id]; w != nil {
		w.cancel()
		delete(m.workers, id)
	}
}

func clone(s *Snapshot, now time.Time) *Snapshot {
	if s == nil {
		return nil
	}
	// Snapshots include nested slices/maps. No caller may mutate shared state.
	data, _ := json.Marshal(s)
	var result Snapshot
	_ = json.Unmarshal(data, &result)
	result.Stale = s.Stale || now.Sub(s.FetchedAt) >= cadence
	return &result
}

func (m *Manager) run(ctx context.Context, route Route, w *worker, changed func()) {
	delay := time.Duration(0)
	failures := 0
	for {
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		select {
		case <-ctx.Done():
			return
		case m.slots <- struct{}{}:
		}
		m.mu.Lock()
		prior := clone(w.snapshot, m.now())
		m.mu.Unlock()
		snapshot, retry, err := fetch(ctx, route, prior, m.now())
		<-m.slots
		if ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		if m.workers[route.ID] != w {
			m.mu.Unlock()
			return
		}
		if err != nil {
			failures++
			if w.snapshot != nil {
				w.snapshot.Stale = true
			}
			delay = time.Minute * time.Duration(1<<min(failures-1, 7))
			if delay > cadence {
				delay = cadence
			}
			if retry > delay {
				delay = retry
			}
			m.mu.Unlock()
			// Failures deliberately have no provider body, credential, or URL logging.
			if changed != nil {
				changed()
			}
			continue
		}
		failures = 0
		w.snapshot = snapshot
		delay = cadence
		// Persist under the same publication fence: an obsolete worker cannot replace
		// its successor's disk snapshot. Different identities also have distinct files.
		_ = saveCache(route, w.key, snapshot)
		m.mu.Unlock()
		if changed != nil {
			changed()
		}
	}
}

func inventoryURL(route Route, cursor string) (string, error) {
	u, err := url.Parse(route.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid source base URL")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/models"
	q := u.Query()
	switch route.Kind {
	case "openrouter":
		u.Path += "/user"
		q.Set("output_modalities", "all")
	case "anthropic":
		q.Set("limit", "1000")
		if cursor != "" {
			q.Set("after_id", cursor)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func fetch(ctx context.Context, route Route, prior *Snapshot, now time.Time) (*Snapshot, time.Duration, error) {
	client := http.DefaultClient
	if route.Client != nil {
		client = route.Client
	}
	privateClient := *client
	// Never forward configured credentials through a redirect.
	privateClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	result := &Snapshot{FetchedAt: now, Models: []modelsource.Model{}}
	ids := make(map[string]bool)
	cursors := make(map[string]bool)
	cursor := ""
	total := 0
	for pageNum := 0; pageNum < 32; pageNum++ {
		endpoint, err := inventoryURL(route, cursor)
		if err != nil {
			return nil, 0, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, 0, err
		}
		req.Header = route.Headers.Clone()
		if req.Header == nil {
			req.Header = make(http.Header)
		}
		req.Header.Set("Accept", "application/json")
		if pageNum == 0 && prior != nil && route.Kind != "anthropic" {
			if prior.ETag != "" {
				req.Header.Set("If-None-Match", prior.ETag)
			}
			if prior.LastModified != "" {
				req.Header.Set("If-Modified-Since", prior.LastModified)
			}
		}
		resp, err := privateClient.Do(req)
		if err != nil {
			return nil, 0, fmt.Errorf("source request failed")
		}
		data, errRead := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
		errClose := resp.Body.Close()
		if resp.StatusCode == http.StatusNotModified && pageNum == 0 && prior != nil && route.Kind != "anthropic" {
			fresh := clone(prior, now)
			fresh.FetchedAt = now
			fresh.Stale = false
			if route.Kind == "openrouter" {
				if err := enrichOpenRouter(ctx, route, &privateClient, fresh); err != nil {
					return nil, 0, err
				}
				b, _ := json.Marshal(fresh.Models)
				sum := sha256.Sum256(b)
				fresh.Revision = hex.EncodeToString(sum[:])
			}
			return fresh, 0, nil
		}
		if resp.StatusCode != http.StatusOK {
			return nil, retryAfter(resp.Header.Get("Retry-After"), now), fmt.Errorf("source HTTP status %d", resp.StatusCode)
		}
		total += len(data)
		if errRead != nil || errClose != nil || total > maxBytes {
			return nil, 0, fmt.Errorf("source response unreadable or too large")
		}
		page, err := modelsource.Decode(route.Kind, data)
		if err != nil {
			return nil, 0, fmt.Errorf("invalid source inventory: %w", err)
		}
		for _, model := range page.Models {
			if ids[model.ID] {
				return nil, 0, fmt.Errorf("duplicate source ID across pages")
			}
			ids[model.ID] = true
			result.Models = append(result.Models, model)
		}
		if pageNum == 0 {
			result.ETag = resp.Header.Get("ETag")
			result.LastModified = resp.Header.Get("Last-Modified")
		}
		if !page.HasMore {
			if route.Kind == "openrouter" {
				if err := enrichOpenRouter(ctx, route, &privateClient, result); err != nil {
					return nil, 0, err
				}
			}
			b, _ := json.Marshal(result.Models)
			sum := sha256.Sum256(b)
			result.Revision = hex.EncodeToString(sum[:])
			return result, 0, nil
		}
		if page.NextCursor == "" || cursors[page.NextCursor] {
			return nil, 0, fmt.Errorf("invalid source pagination")
		}
		cursors[page.NextCursor] = true
		cursor = page.NextCursor
	}
	return nil, 0, fmt.Errorf("source page limit exceeded")
}

func retryAfter(value string, now time.Time) time.Duration {
	var delay time.Duration
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		delay = time.Duration(min(seconds, 86400)) * time.Second
	} else if date, err := http.ParseTime(value); err == nil {
		delay = date.Sub(now)
	}
	if delay < 0 {
		return 0
	}
	if delay > 24*time.Hour {
		return 24 * time.Hour
	}
	return delay
}

type diskSnapshot struct {
	Version  int      `json:"version"`
	Key      string   `json:"key"`
	Snapshot Snapshot `json:"snapshot"`
}

func cachePath(route Route, key string) string {
	return filepath.Join(route.CacheDir, "source-"+key+".json")
}
func readCache(route Route, key string, now time.Time) *Snapshot {
	if route.CacheDir == "" {
		return nil
	}
	path := cachePath(route, key)
	stat, err := os.Lstat(path)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() > maxBytes || stat.Mode().Perm()&0077 != 0 {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var disk diskSnapshot
	if json.Unmarshal(data, &disk) != nil || disk.Version != 1 || disk.Key != key || disk.Snapshot.FetchedAt.IsZero() || disk.Snapshot.FetchedAt.After(now.Add(time.Minute)) || disk.Snapshot.Models == nil {
		return nil
	}
	// Decode through a neutral typed envelope is not enough: cache values also need
	// validation. Recompute the semantic revision to reject partial/corrupt writes.
	b, _ := json.Marshal(disk.Snapshot.Models)
	sum := sha256.Sum256(b)
	if disk.Snapshot.Revision != hex.EncodeToString(sum[:]) {
		return nil
	}
	disk.Snapshot.Stale = true
	return &disk.Snapshot
}
func saveCache(route Route, key string, snapshot *Snapshot) error {
	if route.CacheDir == "" {
		return nil
	}
	if err := os.MkdirAll(route.CacheDir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(diskSnapshot{Version: 1, Key: key, Snapshot: *snapshot})
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(route.CacheDir, ".source-*.tmp")
	if err != nil {
		return err
	}
	path := file.Name()
	defer func() { _ = os.Remove(path) }()
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(path, cachePath(route, key))
}
