package cliproxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogsync"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/watcher/synthesizer"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func sourceWorkerPointer(s *Service, id string) uintptr {
	s.modelSourcesMu.Lock()
	defer s.modelSourcesMu.Unlock()
	if s.modelSources == nil {
		return 0
	}
	var identity uintptr
	s.modelSources.Reconcile(func(route modelcatalogsync.Route) (modelcatalogsync.Route, bool) {
		if route.ID == id {
			// Owner's immutable auth snapshot uniquely identifies each worker.
			identity = reflect.ValueOf(route.Owner.(modelSourceOwner).auth).Pointer()
		}
		return route, true
	})
	return identity
}

func TestSourceLifecycleStaleIdentityCannotReplaceSuccessor(t *testing.T) {
	requests := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Header.Get("Authorization")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	life, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := &internalconfig.Config{ModelSourceSync: internalconfig.ModelSourceSync{Sources: []internalconfig.ModelSource{{Provider: "route", Kind: "openai"}}}, OpenAICompatibility: []internalconfig.OpenAICompatibility{{Name: "route", BaseURL: server.URL}}}
	m := coreauth.NewManager(nil, nil, nil)
	base, err := m.Register(context.Background(), &coreauth.Auth{ID: "source", Provider: "route", Attributes: map[string]string{"api_key": "old", "base_url": server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{cfg: cfg, coreManager: m, antigravityContext: life}
	next := base.Clone()
	next.Attributes["api_key"] = "new"
	next, err = m.Update(context.Background(), next)
	if err != nil {
		t.Fatal(err)
	}
	if base.RegistrationEpoch != next.RegistrationEpoch {
		t.Fatal("test requires same registration epoch")
	}
	s.synchronizeSourceModels(life, cfg, next, "route", nil)
	select {
	case got := <-requests:
		if got != "Bearer new" {
			t.Fatal(got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no source fetch")
	}
	worker := sourceWorkerPointer(s, base.ID)
	s.synchronizeSourceModels(life, cfg, base, "route", nil)
	if sourceWorkerPointer(s, base.ID) != worker {
		t.Fatal("stale auth replaced current worker")
	}
	// A stale disabled registration must not cancel the enabled successor.
	disabled := base.Clone()
	disabled.Disabled = true
	s.registerModelsForAuthWithConfigAndCache(life, cfg, disabled, nil)
	if sourceWorkerPointer(s, base.ID) != worker {
		t.Fatal("stale disable canceled successor")
	}
	// Commit an equivalent config: the same worker (and its retry state) survives.
	copyCfg := *cfg
	if s.commitConfigUpdate(&copyCfg).cfg == nil {
		t.Fatal("commit rejected")
	}
	if sourceWorkerPointer(s, base.ID) != worker {
		t.Fatal("unchanged config reset source cadence/backoff")
	}
	// Old config computations may neither restart nor remove current workers.
	s.synchronizeSourceModels(life, cfg, next, "route", nil)
	if sourceWorkerPointer(s, base.ID) != worker {
		t.Fatal("stale config changed current worker")
	}
	removed := copyCfg
	removed.ModelSourceSync.Sources = nil
	if s.commitConfigUpdate(&removed).cfg == nil {
		t.Fatal("removal commit rejected")
	}
	if sourceWorkerPointer(s, base.ID) != 0 {
		t.Fatal("removed source still running")
	}
}

func TestSourceLifecycleRemovedConfigAuthCannotRestart(t *testing.T) {
	cfg := &internalconfig.Config{ModelSourceSync: internalconfig.ModelSourceSync{Sources: []internalconfig.ModelSource{{Provider: "route", Kind: "openai"}}}, OpenAICompatibility: []internalconfig.OpenAICompatibility{{Name: "route", BaseURL: "http://example.invalid", APIKeyEntries: []internalconfig.OpenAICompatibilityAPIKey{{APIKey: "key"}}}}}
	auths, err := synthesizer.NewConfigSynthesizer().Synthesize(&synthesizer.SynthesisContext{Config: cfg, Now: time.Now(), IDGenerator: synthesizer.NewStableIDGenerator()})
	if err != nil || len(auths) != 1 {
		t.Fatalf("synthesize: %v (%d auths)", err, len(auths))
	}
	route, _, ok := modelSourceRoute(cfg, auths[0], "route")
	if !ok {
		t.Fatal("config route missing")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &Service{cfg: cfg, modelSources: modelcatalogsync.New()}
	s.modelSources.Ensure(ctx, route, nil)
	next := *cfg
	next.OpenAICompatibility = []internalconfig.OpenAICompatibility{{Name: "route", BaseURL: "http://example.invalid"}}
	s.commitConfigUpdate(&next)
	if sourceWorkerPointer(s, auths[0].ID) != 0 {
		t.Fatal("removed config auth still running")
	}
	if _, _, valid := modelSourceRoute(&next, auths[0], "route"); valid {
		t.Fatal("removed config auth can restart before auth reconciliation")
	}
}

func TestSourceLifecycleReconcileRouteChanges(t *testing.T) {
	cfg := &internalconfig.Config{ModelSourceSync: internalconfig.ModelSourceSync{Sources: []internalconfig.ModelSource{{Provider: "route", Kind: "openai"}}}, OpenAICompatibility: []internalconfig.OpenAICompatibility{{Name: "route", BaseURL: "http://example.invalid"}}}
	a := &coreauth.Auth{ID: "source", Provider: "route", Attributes: map[string]string{"api_key": "key"}}
	route, _, ok := modelSourceRoute(cfg, a, "route")
	if !ok {
		t.Fatal("route missing")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &Service{cfg: cfg, modelSources: modelcatalogsync.New()}
	s.modelSources.Ensure(ctx, route, nil)
	next := *cfg
	next.ProxyURL = "http://localhost:9999"
	s.commitConfigUpdate(&next)
	if sourceWorkerPointer(s, a.ID) != 0 {
		t.Fatal("proxy change retained obsolete worker")
	}
	s.modelSources.Ensure(ctx, route, nil)
	home := *cfg
	home.Home.Enabled = true
	s.commitConfigUpdate(&home)
	if sourceWorkerPointer(s, a.ID) != 0 {
		t.Fatal("Home takeover retained source worker")
	}
}
