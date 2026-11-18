//go:build linux && cgo

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// sqlBudgets are ratchets: SQL statements (Query/QueryRow/Exec) per
// handleMethod call after phase 2. They may only go down in later phases.
var sqlBudgets = map[string]map[string]int64{
	// Before phases 0–2 (HEAD 92bfe293): identity 22/22/22/35/38 = 139,
	// quota 22/22/22/38/42 = 146 (auth/pick/before/after/settle = cycle).
	"identity": {"auth": 0, "pick": 0, "before": 0, "after": 14, "settle": 17, "cycle": 31},
	"quota":    {"auth": 0, "pick": 1, "before": 0, "after": 27, "settle": 21, "cycle": 49},
}

type cycleCounts map[string]sqlCounts

// measureCycle runs one auth/pick/before/after/settle cycle through
// handleMethod and returns per-method SQL counts.
func measureCycle(t *testing.T, attempt string, r pluginapi.RequestInterceptRequest, pick pluginapi.SchedulerPickRequest) cycleCounts {
	t.Helper()
	out := cycleCounts{}
	call := func(name, method string, v any) {
		t.Helper()
		b, _ := json.Marshal(v)
		start := readSQLCounts()
		var statements []string
		sqlTrace = func(q string) { statements = append(statements, q) }
		raw, err := handleMethod(method, b)
		sqlTrace = nil
		if attempt == "measured" {
			for _, q := range statements {
				t.Logf("TRACE %s: %s", name, q)
			}
		}
		out[name] = readSQLCounts().sub(start)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var e pluginabi.Envelope
		if err = json.Unmarshal(raw, &e); err != nil || !e.OK {
			t.Fatalf("%s failed: %s", name, raw)
		}
		switch name {
		case "auth":
			var a pluginapi.FrontendAuthResponse
			_ = json.Unmarshal(e.Result, &a)
			if !a.Authenticated {
				t.Fatal("auth rejected")
			}
		case "pick":
			var p pluginapi.SchedulerPickResponse
			_ = json.Unmarshal(e.Result, &p)
			if p.Reject || p.AuthID == "" {
				t.Fatalf("pick rejected: %#v", p)
			}
		case "before", "after":
			var res pluginapi.RequestInterceptResponse
			_ = json.Unmarshal(e.Result, &res)
			if res.Terminate {
				t.Fatalf("%s rejected: %s", name, res.ResponseBody)
			}
		}
	}
	r.AttemptID = attempt
	pick.Options.Metadata = map[string]any{"caller_scope": session.CallerScope(r.Principal)}
	call("auth", pluginabi.MethodFrontendAuthAuthenticate, pluginapi.FrontendAuthRequest{Method: http.MethodPost, Path: "/v1/chat/completions", Headers: http.Header{"Authorization": {"Bearer test-secret"}}})
	call("pick", pluginabi.MethodSchedulerPick, pick)
	before := r
	before.AttemptID = ""
	call("before", pluginabi.MethodRequestInterceptBefore, before)
	call("after", pluginabi.MethodRequestInterceptAfter, r)
	call("settle", pluginabi.MethodUsageHandle, pluginapi.UsageRecord{AttemptID: attempt, RequestID: attempt + "-r", Provider: r.Provider, Model: r.Model, RequestedAt: time.Unix(1_800_000_000, 0), Detail: pluginapi.UsageDetail{InputTokens: 10, OutputTokens: 1, TotalTokens: 11}})
	var total sqlCounts
	for _, c := range out {
		total = sqlCounts{Queries: total.Queries + c.Queries, Execs: total.Execs + c.Execs, Txs: total.Txs + c.Txs}
	}
	out["cycle"] = total
	return out
}

func identityBudgetFixture(t *testing.T) (pluginapi.RequestInterceptRequest, pluginapi.SchedulerPickRequest) {
	_, r := identityFixture(t)
	return r, pluginapi.SchedulerPickRequest{Provider: "p", Model: "m", Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "auth-1", Provider: "p"}}}
}

func quotaBudgetFixture(t *testing.T) (pluginapi.RequestInterceptRequest, pluginapi.SchedulerPickRequest) {
	now := int64(1000)
	poolClock(t, &now)
	path, r := policyFixture(t)
	if err := withLedger(path, true, func(l *Ledger) error {
		u := l.Users["u"]
		u.LimitUSD = "100"
		u.PoolShares = map[string]string{"p": "100"}
		l.Users["u"] = u
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	configState.Lock()
	configState.cfg.Pools = PoolConfig{"p": {Mode: "reported", ReportedMaxAgeSeconds: 600}}
	configState.Unlock()
	var obs []pluginapi.ProviderQuotaObservation
	for _, id := range []string{"a", "b"} {
		obs = append(obs, pluginapi.ProviderQuotaObservation{AuthID: id, ObservedAt: time.Unix(now, 0), Signals: map[string]string{"x-ratelimit-limit-requests": "1000", "x-ratelimit-remaining-requests": "1000", "x-ratelimit-reset-requests": "2000"}})
	}
	r.AuthID = "a"
	r.ProviderPoolAuthIDs = []string{"a", "b"}
	r.ProviderPoolQuota = obs
	pick := pluginapi.SchedulerPickRequest{Provider: "p", Model: "alias", Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "a", Provider: "p"}, {ID: "b", Provider: "p"}}, ProviderPools: map[string][]pluginapi.ProviderQuotaObservation{"p": obs}}
	return r, pick
}

func TestSQLStatementBudgets(t *testing.T) {
	for _, mode := range []string{"identity", "quota"} {
		t.Run(mode, func(t *testing.T) {
			var r pluginapi.RequestInterceptRequest
			var pick pluginapi.SchedulerPickRequest
			if mode == "identity" {
				r, pick = identityBudgetFixture(t)
			} else {
				r, pick = quotaBudgetFixture(t)
			}
			// Warm-up cycle: the first call opens the cached handles.
			measureCycle(t, "warm", r, pick)
			got := measureCycle(t, "measured", r, pick)
			for _, name := range []string{"auth", "pick", "before", "after", "settle", "cycle"} {
				c := got[name]
				t.Logf("%s %-6s statements=%d (queries=%d execs=%d) txs=%d", mode, name, c.Statements(), c.Queries, c.Execs, c.Txs)
			}
			for name, budget := range sqlBudgets[mode] {
				if n := got[name].Statements(); n > budget {
					t.Errorf("%s %s: %d SQL statements exceed budget %d", mode, name, n, budget)
				}
			}
		})
	}
}
