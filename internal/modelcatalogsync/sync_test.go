package modelcatalogsync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelsource"
)

func TestFetchLastGoodConditionalEmptyAndFailure(t *testing.T) {
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	mode := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("path %s", r.URL.Path)
		}
		switch mode {
		case 0:
			w.Header().Set("ETag", "revision-1")
			_, _ = w.Write([]byte(`{"data":[{"id":"exact-ID"}]}`))
		case 1:
			if r.Header.Get("If-None-Match") != "revision-1" {
				t.Error("missing validator")
			}
			w.WriteHeader(304)
		case 2:
			_, _ = w.Write([]byte(`{"data":[]}`))
		case 3:
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(429)
		case 4:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer server.Close()
	route := Route{Kind: "openai", BaseURL: server.URL + "/v1"}
	first, _, err := fetch(context.Background(), route, nil, now)
	if err != nil || len(first.Models) != 1 {
		t.Fatalf("first: %+v %v", first, err)
	}
	mode = 1
	second, _, err := fetch(context.Background(), route, first, now.Add(time.Hour))
	if err != nil || second.Revision != first.Revision || !second.FetchedAt.Equal(now.Add(time.Hour)) || second.Stale {
		t.Fatalf("304: %+v %v", second, err)
	}
	mode = 2
	empty, _, err := fetch(context.Background(), route, second, now)
	if err != nil || empty.Models == nil || len(empty.Models) != 0 {
		t.Fatalf("empty: %+v %v", empty, err)
	}
	mode = 3
	_, retry, err := fetch(context.Background(), route, first, now)
	if err == nil || retry != 10*time.Minute {
		t.Fatalf("429 retry %s %v", retry, err)
	}
	mode = 4
	if _, _, err = fetch(context.Background(), route, first, now); err == nil {
		t.Fatal("missing inventory accepted")
	}
	if len(first.Models) != 1 {
		t.Fatal("prior mutated")
	}
}

func TestAnthropicPaginationIsAtomic(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			_, _ = w.Write([]byte(`{"data":[{"id":"a"}],"has_more":true,"last_id":"a"}`))
			return
		}
		if r.URL.Query().Get("after_id") != "a" {
			t.Error("missing cursor")
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"b"}],"has_more":false}`))
	}))
	defer server.Close()
	snapshot, _, err := fetch(context.Background(), Route{Kind: "anthropic", BaseURL: server.URL}, nil, time.Now())
	if err != nil || len(snapshot.Models) != 2 {
		t.Fatalf("pagination %+v %v", snapshot, err)
	}
}

func TestRedirectDoesNotForwardCredentials(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
	defer server.Close()
	_, _, err := fetch(context.Background(), Route{Kind: "openai", BaseURL: server.URL, Headers: http.Header{"Authorization": {"Bearer private"}}}, nil, time.Now())
	if err == nil || hits.Load() != 0 {
		t.Fatal("redirect followed")
	}
}

func TestPrivateCacheIdentityAndStale(t *testing.T) {
	now := time.Now()
	route := Route{Kind: "openai", BaseURL: "https://example.test/v1", CacheDir: t.TempDir(), Headers: http.Header{"Authorization": {"Bearer one"}}}
	key := routeKey(route)
	// Build exactly the same semantic revision as successful publication.
	snapshot := &Snapshot{Models: []modelsource.Model{}, FetchedAt: now}
	data, _ := json.Marshal(snapshot.Models)
	sum := sha256.Sum256(data)
	snapshot.Revision = hex.EncodeToString(sum[:])
	if err := saveCache(route, key, snapshot); err != nil {
		t.Fatal(err)
	}
	cached := readCache(route, key, now)
	if cached == nil || !cached.Stale {
		t.Fatal("cache not stale")
	}
	stat, err := os.Stat(cachePath(route, key))
	if err != nil || stat.Mode().Perm() != 0600 {
		t.Fatal("cache permissions")
	}
	route.Headers.Set("Authorization", "Bearer two")
	if routeKey(route) == key || readCache(route, routeKey(route), now) != nil {
		t.Fatal("credential scopes mixed")
	}
	if err := os.Chmod(cachePath(route, key), 0644); err != nil {
		t.Fatal(err)
	}
	if readCache(route, key, now) != nil {
		t.Fatal("public cache accepted")
	}
}
