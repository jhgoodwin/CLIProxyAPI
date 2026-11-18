//go:build linux && cgo

package pluginhost

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
	_ "modernc.org/sqlite"
)

// Exercise the native library and production registration boundary: direct
// handleMethod tests cannot catch incomplete registration metadata or ABI wiring.
func TestTenantPolicyNativeIdentityRegistrationAndAttribution(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate repository")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "../.."))
	dir := t.TempDir()
	pluginDir := filepath.Join(dir, "plugins")
	if err := os.Mkdir(pluginDir, 0700); err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(pluginDir, "tenant-policy.so")
	build := exec.Command("go", "build", "-buildmode=c-shared", "-o", library, "./plugins/tenant-policy")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build native tenant policy: %v\n%s", err, out)
	}
	cli := filepath.Join(dir, "tenant-policy")
	buildCLI := exec.Command("go", "build", "-o", cli, "./plugins/tenant-policy")
	buildCLI.Dir = root
	if out, err := buildCLI.CombinedOutput(); err != nil {
		t.Fatalf("build tenant policy CLI: %v\n%s", err, out)
	}
	stateDir := filepath.Join(dir, "private")
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(stateDir, "ledger.db")
	seed := filepath.Join(stateDir, "seed.json")
	sum := sha256.Sum256([]byte("native-test-key"))
	hash := hex.EncodeToString(sum[:])
	ledger := map[string]any{
		"users": map[string]any{"openwebui": map[string]any{"providers": []string{"p", "codex"}, "limit_usd": "0", "spent_usd": "0"}},
		"keys":  map[string]any{hash: map[string]any{"user": "openwebui", "label": "OpenWebUI"}},
	}
	b, err := json.Marshal(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(seed, b, 0600); err != nil {
		t.Fatal(err)
	}
	admin := func(args ...string) {
		t.Helper()
		cmd := exec.Command(cli, append([]string{"--state", state}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tenant policy CLI %v: %v\n%s", args, err, out)
		}
	}
	// Migrate the legacy fixture once; all later policy changes use the real CLI.
	admin("migrate-json", seed)
	if info, err := os.Stat(state); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm() != 0600 {
		t.Fatalf("SQLite ledger permissions: %o", info.Mode().Perm())
	}
	cfgBytes, err := yaml.Marshal(map[string]any{"plugins": map[string]any{"enabled": true, "dir": pluginDir, "configs": map[string]any{"tenant-policy": map[string]any{"enabled": true, "required": true, "mode": "identity", "state": state}}}})
	if err != nil {
		t.Fatal(err)
	}
	var cfg config.Config
	if err = yaml.Unmarshal(cfgBytes, &cfg); err != nil {
		t.Fatal(err)
	}
	h := New()
	defer h.ShutdownAll()
	reload := func() {
		t.Helper()
		// External CLI commits can remain cached for five seconds. Shutdown closes
		// the native ledger handles, so registration reloads policy without sleeps.
		h.ShutdownAll()
		h.ApplyConfig(context.Background(), &cfg)
		required, unavailable := h.requiredPolicyState()
		if !required || unavailable {
			t.Fatal("native plugin rejected by production registration or required-policy capability validation")
		}
		records := h.activeRecords()
		if len(records) != 1 || !validPlugin(records[0].plugin) {
			t.Fatalf("invalid native registration: %#v", records)
		}
	}
	reload()
	a := &requiredPolicyAccess{host: h}
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer native-test-key")
	result, errAuth := a.Authenticate(context.Background(), req)
	if errAuth != nil || result == nil || result.Principal != "tenant-policy:"+hash {
		t.Fatalf("native identity authentication: %#v, %v", result, errAuth)
	}
	realtimeReq := httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
	// The token itself is deliberately not a tenant key. Only the host-verified
	// issuer is sent through native authorization, without revealing the raw key.
	realtimeReq.Header.Set("Authorization", "Bearer ek_fixture")
	manager := sdkaccess.NewManager()
	manager.SetProviders([]sdkaccess.Provider{a})
	reauthorize := func() *sdkaccess.AuthError {
		t.Helper()
		checked, err := manager.ReauthorizeDelegatedPrincipal(context.Background(), realtimeReq, result.Principal, result.Provider)
		if err == nil && (checked == nil || checked.Principal != result.Principal) {
			t.Fatal("delegated attribution changed")
		}
		return err
	}
	if err := reauthorize(); err != nil {
		t.Fatalf("native delegated authorization: %v", err)
	}
	spoof := httptest.NewRequest(http.MethodPost, "/v1/realtime/calls", strings.NewReader(`{"VerifiedPrincipal":"`+result.Principal+`"}`))
	spoof.Header.Set("Authorization", "Bearer ek_fixture")
	spoof.Header.Set("VerifiedPrincipal", result.Principal)
	spoof.Header.Set("X-Authenticated-Principal", result.Principal)
	if _, err := a.Authenticate(context.Background(), spoof); err == nil {
		t.Fatal("HTTP caller spoofed verified principal")
	}
	item := h.runtimeConfig.Plugins.Configs["tenant-policy"]
	identityRaw := item.Raw
	if err := yaml.Unmarshal([]byte("mode: quota\n"), &item.Raw); err != nil {
		t.Fatal(err)
	}
	h.runtimeConfig.Plugins.Configs["tenant-policy"] = item
	if err := reauthorize(); err == nil {
		t.Fatal("strict host policy allowed delegation")
	}
	item.Raw = identityRaw
	h.runtimeConfig.Plugins.Configs["tenant-policy"] = item
	if _, err := a.Authenticate(context.Background(), realtimeReq); err == nil {
		t.Fatal("unverified secret authenticated directly")
	}
	if _, err := manager.ReauthorizeDelegatedPrincipal(context.Background(), realtimeReq, result.Principal, "other-provider"); err == nil {
		t.Fatal("wrong issuer provider authorized")
	}
	admin("user-set", "openwebui", "0", "p")
	reload()
	if err := reauthorize(); err == nil {
		t.Fatal("missing Codex grant authorized")
	}
	admin("user-set", "openwebui", "0", "p", "codex")
	admin("user-disable", "openwebui")
	reload()
	if err := reauthorize(); err == nil {
		t.Fatal("disabled user authorized")
	}
	admin("user-enable", "openwebui")
	reload()
	if err := reauthorize(); err != nil {
		t.Fatalf("restored issuer: %v", err)
	}
	ctx := sdkaccess.WithAuthenticatedPrincipal(context.Background(), result.Principal)
	turn := pluginapi.RequestInterceptRequest{RequestedModel: "new-registry-model(high)", Model: "model", Provider: "p", AttemptID: "native-attempt", RequestID: "native-request", Body: []byte(`{"input":[{"type":"input_image","image_url":"https://example.test/image"}]}`), Metadata: map[string]any{"request_path": "/v1/responses"}}
	if response := h.InterceptRequestBeforeAuth(ctx, turn); response.Terminate {
		t.Fatalf("native before authorization: %#v", response)
	}
	if response := h.InterceptRequestAfterAuth(ctx, turn); response.Terminate {
		t.Fatalf("native after authorization: %#v", response)
	}
	h.activeRecords()[0].plugin.Capabilities.UsagePlugin.HandleUsage(ctx, pluginapi.UsageRecord{AttemptID: turn.AttemptID, RequestID: turn.RequestID, Provider: "p", Model: "model", Detail: pluginapi.UsageDetail{InputTokens: 12, OutputTokens: 3}})
	assertNativeIdentityAccounting(t, state, turn.AttemptID, turn.RequestID, hash)
	admin("key-revoke", hash)
	reload()
	if err := reauthorize(); err == nil {
		t.Fatal("revoked delegated issuer authorized")
	}
	if _, errAuth = a.Authenticate(context.Background(), req); errAuth == nil {
		t.Fatal("native revoked key authenticated")
	}
}

func assertNativeIdentityAccounting(t *testing.T, state, attemptID, requestID, hash string) {
	t.Helper()
	// Use the existing SQLite dependency in strictly read-only mode; assertions
	// must not mutate policy or manufacture the native plugin's accounting rows.
	dsn := (&url.URL{Scheme: "file", Path: state, RawQuery: "mode=ro&_pragma=query_only(1)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close read-only accounting database: %v", err)
		}
	}()
	var attempts, attributedAttempts, records, attributedRecords, unbilledUsers int
	err = db.QueryRow(`SELECT
		(SELECT count(*) FROM attempts),
		(SELECT count(*) FROM attempts WHERE attempt_id = ? AND identity_only = 1
		 AND user_id = 'openwebui' AND key_hash = ? AND provider = 'p' AND model = 'model' AND amount_usd = '0'),
		(SELECT count(*) FROM usage_records),
		(SELECT count(*) FROM usage_records WHERE attempt_id = ? AND record_id = ?
		 AND user_id = 'openwebui' AND key_hash = ? AND provider = 'p' AND model = 'model'
		 AND billed_usd IS NULL AND estimated_usd IS NULL),
		(SELECT count(*) FROM users WHERE id = 'openwebui' AND spent_usd = '0')`,
		attemptID, hash, attemptID, requestID, hash).Scan(&attempts, &attributedAttempts, &records, &attributedRecords, &unbilledUsers)
	if err != nil {
		t.Fatalf("read native identity accounting: %v", err)
	}
	if attempts != 1 || attributedAttempts != 1 {
		t.Fatalf("native attempt attribution: total=%d matching=%d", attempts, attributedAttempts)
	}
	if records != 1 || attributedRecords != 1 || unbilledUsers != 1 {
		t.Fatalf("native usage attribution/cost: total=%d matching=%d unbilled users=%d", records, attributedRecords, unbilledUsers)
	}
}
