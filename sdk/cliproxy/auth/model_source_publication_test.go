package auth

import (
	"context"
	"testing"
)

func TestModelSourcePublicationFullIdentity(t *testing.T) {
	for _, name := range []string{"attributes", "proxy", "disable", "remove-readd"} {
		t.Run(name, func(t *testing.T) {
			m := NewManager(nil, nil, nil)
			base, err := m.Register(context.Background(), &Auth{ID: "source", Provider: "route", Attributes: map[string]string{"api_key": "old"}})
			if err != nil {
				t.Fatal(err)
			}
			next := base.Clone()
			switch name {
			case "attributes":
				next.Attributes["api_key"] = "new"
			case "proxy":
				next.ProxyURL = "http://localhost:1234"
			case "disable":
				next.Disabled = true
			case "remove-readd":
				m.Remove(context.Background(), base.ID)
			}
			if name == "remove-readd" {
				next, err = m.Register(context.Background(), next)
			} else {
				next, err = m.Update(context.Background(), next)
			}
			if err != nil {
				t.Fatal(err)
			}
			called := false
			if m.PublishModelSourceIfCurrent(base, func() bool { called = true; return true }) || called {
				t.Fatal("obsolete source identity published")
			}
			if !m.PublishModelSourceIfCurrent(next, func() bool { return true }) {
				t.Fatal("current identity rejected")
			}
			if m.PublishModelSourceIfAbsent(base.ID, func() bool { t.Fatal("re-added auth removed"); return true }) {
				t.Fatal("present auth accepted as absent")
			}
		})
	}
}

func TestModelSourcePublicationHoldsMutationGate(t *testing.T) {
	m := NewManager(nil, nil, nil)
	base, err := m.Register(context.Background(), &Auth{ID: "source", Provider: "route", Attributes: map[string]string{"api_key": "key"}})
	if err != nil {
		t.Fatal(err)
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		m.PublishModelSourceIfCurrent(base, func() bool { close(entered); <-release; return true })
		close(done)
	}()
	<-entered
	// The mutation gate itself is the deterministic assertion; no timer race.
	value, ok := m.authMutationLocks.Load(base.ID)
	if !ok {
		t.Fatal("mutation gate unavailable")
	}
	gate := value.(chan struct{})
	select {
	case gate <- struct{}{}:
		<-gate
		t.Fatal("publication did not hold mutation gate")
	default:
	}
	close(release)
	<-done
}
