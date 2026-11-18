package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestBuildClientQuotaAccountsMasksAndFormats(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	observed := now.Add(-time.Minute)
	auths := []*auth.Auth{
		{ID: "codex-b", Provider: "codex", Label: "bob@example.com", Quota: auth.QuotaState{ObservedAt: observed, Signals: map[string]string{
			"X-Codex-Primary-Used-Percent":           "40",
			"X-Codex-Primary-Window-Minutes":         "300",
			"X-Codex-Primary-Reset-After-Seconds":    "7260", // 2.0h after "now"
			"X-Codex-Secondary-Used-Percent":         "75",
			"X-Codex-Secondary-Window-Minutes":       "10080",
			"X-Codex-Secondary-Reset-At":             "1800036000", // 10h
			"X-Codex-Credits-Balance":                "12.5",
			"X-Codex-Plan-Type":                      "pro",
			"X-Codex-Bengalfox-Limit-Name":           "GPT-Spark",
			"X-Codex-Bengalfox-Primary-Used-Percent": "10",
		}}},
		{ID: "codex-a", Provider: "codex", Label: "alice@example.com"},
		{ID: "claude-a", Provider: "claude", Quota: auth.QuotaState{ObservedAt: observed, Signals: map[string]string{
			"Anthropic-Ratelimit-Unified-5h-Utilization": "0.25",
			"Anthropic-Ratelimit-Unified-5h-Reset":       "1799999000", // already passed
			"Anthropic-Ratelimit-Unified-7d-Utilization": "0.5",
			"Anthropic-Ratelimit-Unified-7d-Reset":       "1800360000",
		}}},
		{ID: "codex-disabled", Provider: "codex", Disabled: true},
	}
	got := buildClientQuotaAccounts(auths, now)
	if len(got) != 3 {
		t.Fatalf("accounts = %d, want 3 (disabled excluded): %#v", len(got), got)
	}
	raw, _ := json.Marshal(got)
	for _, secret := range []string{"codex-a", "codex-b", "claude-a", "alice@", "bob@"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("response leaked %q: %s", secret, raw)
		}
	}
	if got[0].Name != "Claude #1" || got[1].Name != "Codex #1" || got[2].Name != "Codex #2" {
		t.Fatalf("names = %q %q %q", got[0].Name, got[1].Name, got[2].Name)
	}
	if want := "Claude #1 100%/5h (reset since last seen), 50%/week (reset 100hrs)"; got[0].Display != want {
		t.Fatalf("claude display = %q, want %q", got[0].Display, want)
	}
	if want := "Codex #1 no quota observed yet"; got[1].Display != want {
		t.Fatalf("empty codex display = %q, want %q", got[1].Display, want)
	}
	if want := "Codex #2 60%/5h (reset 2hrs), 90%/GPT-Spark primary, 25%/week (reset 10hrs), 12.5 credits"; got[2].Display != want {
		t.Fatalf("codex display = %q, want %q", got[2].Display, want)
	}
	if got[2].Plan != "pro" || got[2].Credits == nil || *got[2].Credits.Balance != 12.5 {
		t.Fatalf("codex details = %#v", got[2])
	}
}

func TestBuildClientQuotaAccountsCooldown(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	got := buildClientQuotaAccounts([]*auth.Auth{{ID: "x", Provider: "codex", Quota: auth.QuotaState{Exceeded: true, NextRecoverAt: now.Add(90 * time.Minute)}}}, now)
	if len(got) != 1 || got[0].Status != "cooldown" || got[0].RecoverInSeconds != 5400 || !strings.HasSuffix(got[0].Display, "cooling down 1.5hrs") {
		t.Fatalf("cooldown account = %#v", got)
	}
}

func TestClientQuotaRouteRequiresClientAuth(t *testing.T) {
	server := newTestServer(t)
	if _, err := server.handlers.AuthManager.Register(context.Background(), &auth.Auth{ID: "secret-id", Provider: "codex", Label: "owner@example.com"}); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	unauth := httptest.NewRecorder()
	server.engine.ServeHTTP(unauth, httptest.NewRequest(http.MethodGet, "/v1/quota", nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, body=%s", unauth.Code, unauth.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/v1/quota", nil)
	req.Header.Set("Authorization", "Bearer test-key")
	rec := httptest.NewRecorder()
	server.engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"Codex #1"`) || strings.Contains(body, "secret-id") || strings.Contains(body, "owner@") {
		t.Fatalf("body = %s", body)
	}
}
