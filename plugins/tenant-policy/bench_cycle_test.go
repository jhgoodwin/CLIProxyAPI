//go:build linux && cgo

package main

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestBenchRequestCycle measures one full proxied request cycle through
// handleMethod against a COPY of a real ledger. It only uses APIs shared with
// the legacy JSON store so the same file can benchmark both implementations.
//
//	TENANT_POLICY_BENCH_STATE=/tmp/copy/ledger.db TENANT_POLICY_BENCH_N=200 \
//	  go test -count=1 -run '^TestBenchRequestCycle$' -v ./plugins/tenant-policy/
func TestBenchRequestCycle(t *testing.T) {
	state := os.Getenv("TENANT_POLICY_BENCH_STATE")
	if state == "" {
		t.Skip("set TENANT_POLICY_BENCH_STATE to a ledger copy")
	}
	n, _ := strconv.Atoi(os.Getenv("TENANT_POLICY_BENCH_N"))
	if n <= 0 {
		n = 50
	}
	configState.Lock()
	previous := configState.cfg
	configState.cfg = policyConfig{Mode: "identity", Enabled: true, Required: true, State: state}
	configState.Unlock()
	t.Cleanup(func() {
		configState.Lock()
		configState.cfg = previous
		configState.Unlock()
	})
	var hash string
	if err := withLedger(state, false, func(l *Ledger) error {
		keys := make([]string, 0, len(l.Keys))
		for h, k := range l.Keys {
			if !k.Revoked && !l.Users[k.User].Disabled {
				keys = append(keys, h)
			}
		}
		sort.Strings(keys)
		if len(keys) == 0 {
			return fmt.Errorf("no active key")
		}
		hash = keys[0]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	call := func(method string, v any) {
		b, _ := json.Marshal(v)
		raw, err := handleMethod(method, b)
		if err != nil {
			t.Fatal(err)
		}
		var e pluginabi.Envelope
		if err = json.Unmarshal(raw, &e); err != nil || !e.OK {
			t.Fatalf("%s failed: %s", method, raw)
		}
		if method == pluginabi.MethodRequestInterceptBefore || method == pluginabi.MethodRequestInterceptAfter {
			var r pluginapi.RequestInterceptResponse
			_ = json.Unmarshal(e.Result, &r)
			if r.Terminate {
				t.Fatalf("%s rejected: %s", method, r.ResponseBody)
			}
		}
		if method == pluginabi.MethodFrontendAuthAuthenticate {
			var r pluginapi.FrontendAuthResponse
			_ = json.Unmarshal(e.Result, &r)
			if !r.Authenticated {
				t.Fatal("authentication failed")
			}
		}
	}
	p := principal(hash)
	run := time.Now().UnixNano()
	durations := make([]time.Duration, 0, n)
	ioBefore := procIO(t)
	sizeBefore := ledgerFootprint(state)
	for i := 0; i < n; i++ {
		attempt := fmt.Sprintf("bench-%d-%d", run, i)
		start := time.Now()
		call(pluginabi.MethodFrontendAuthAuthenticate, pluginapi.FrontendAuthRequest{VerifiedPrincipal: p, Method: "GET", Path: "/v1/realtime"})
		call(pluginabi.MethodSchedulerPick, pluginapi.SchedulerPickRequest{Provider: "codex", Model: "gpt-bench", Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "auth-1", Provider: "codex"}}, Options: pluginapi.SchedulerOptions{Metadata: map[string]any{"caller_scope": session.CallerScope(p)}}})
		ir := pluginapi.RequestInterceptRequest{Principal: p, RequestedModel: "gpt-bench", Model: "gpt-bench", Provider: "codex", AuthID: "auth-1", AttemptID: attempt, Body: []byte(`{"input":"hi"}`), Metadata: map[string]any{"request_path": "/v1/responses"}}
		call(pluginabi.MethodRequestInterceptBefore, ir)
		call(pluginabi.MethodRequestInterceptAfter, ir)
		call(pluginabi.MethodUsageHandle, pluginapi.UsageRecord{AttemptID: attempt, RequestID: attempt + "-r", Provider: "codex", Model: "gpt-bench", RequestedAt: time.Now(), Detail: pluginapi.UsageDetail{InputTokens: 100, OutputTokens: 10, TotalTokens: 110}})
		durations = append(durations, time.Since(start))
	}
	ioAfter := procIO(t)
	sizeAfter := ledgerFootprint(state)
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	pct := func(q float64) time.Duration { return durations[int(q*float64(len(durations)-1))] }
	t.Logf("cycles=%d median=%v p90=%v max=%v", n, pct(0.5), pct(0.9), durations[len(durations)-1])
	t.Logf("per cycle: wchar=%d B write_bytes=%d B; ledger footprint growth=%d B total (%d B/cycle)",
		(ioAfter["wchar"]-ioBefore["wchar"])/int64(n), (ioAfter["write_bytes"]-ioBefore["write_bytes"])/int64(n), sizeAfter-sizeBefore, (sizeAfter-sizeBefore)/int64(n))
}

func procIO(t *testing.T) map[string]int64 {
	b, err := os.ReadFile("/proc/self/io")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(line, ": "); ok {
			out[k], _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return out
}

func ledgerFootprint(path string) int64 {
	var total int64
	for _, name := range []string{path, path + "-wal"} {
		if fi, err := os.Stat(name); err == nil {
			total += fi.Size()
		}
	}
	return total
}
