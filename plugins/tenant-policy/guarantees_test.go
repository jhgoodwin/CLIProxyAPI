//go:build linux && cgo

package main

// Guarantee suite (design §7, G1–G7). These tests drive the plugin through
// handleMethod, settle and the CLI and only use APIs that also exist at
// 92bfe293, so they can be run against the code before any behaviour change.

import (
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// spendTables hold admission spending; facts tables are deliberately excluded.
var spendTables = []string{"users", "pool_windows", "pool_window_users", "reported_window_attempts", "credit_account_attempts", "attempts", "attempt_events"}

// tableDump reads tables through an independent read-only connection.
func tableDump(t *testing.T, path string, tables ...string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if errClose := db.Close(); errClose != nil {
			t.Error(errClose)
		}
	}()
	var b strings.Builder
	for _, name := range tables {
		rows, err := db.Query(`SELECT * FROM ` + name + ` ORDER BY 1, 2`)
		if err != nil {
			rows, err = db.Query(`SELECT * FROM ` + name + ` ORDER BY 1`)
		}
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		fmt.Fprintf(&b, "%s %v\n", name, cols)
		for rows.Next() {
			values := make([]sql.NullString, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err = rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "  %v\n", values)
		}
		if err = rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return b.String()
}

func scalar(t *testing.T, path, query string, args ...any) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if errClose := db.Close(); errClose != nil {
			t.Error(errClose)
		}
	}()
	var v sql.NullString
	if err = db.QueryRow(query, args...).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v.String
}

func afterCall(t *testing.T, r pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	t.Helper()
	return invokePolicy(t, pluginabi.MethodRequestInterceptAfter, r)
}

func pickCall(t *testing.T, principalValue string, req pluginapi.SchedulerPickRequest) (pluginabi.Envelope, pluginapi.SchedulerPickResponse) {
	t.Helper()
	if req.Options.Metadata == nil {
		req.Options.Metadata = map[string]any{}
	}
	req.Options.Metadata["caller_scope"] = session.CallerScope(principalValue)
	b, _ := json.Marshal(req)
	raw, err := handleMethod(pluginabi.MethodSchedulerPick, b)
	if err != nil {
		t.Fatal(err)
	}
	var e pluginabi.Envelope
	if err = json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	var picked pluginapi.SchedulerPickResponse
	if e.OK {
		_ = json.Unmarshal(e.Result, &picked)
	}
	return e, picked
}

func configuredPoolFixture(t *testing.T, capacity int64) (string, pluginapi.RequestInterceptRequest) {
	t.Helper()
	now := int64(100)
	poolClock(t, &now)
	path, r := policyFixture(t)
	if err := withLedger(path, true, func(l *Ledger) error {
		u := l.Users["u"]
		u.PoolShares = map[string]string{"p": "100"}
		l.Users["u"] = u
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	configState.Lock()
	configState.cfg.Pools = PoolConfig{"p": {CapacityPerAccount: capacity, WindowSeconds: 1000}}
	configState.cfg.Models["alias"] = modelPolicy{Provider: "p", UpstreamModel: "m", PoolOnly: true}
	configState.Unlock()
	r.AuthID = "account"
	r.ProviderPoolAuthIDs = []string{"account"}
	return path, r
}

// G1: the same (attempt, request) settled twice across a restart counts once.
func TestGuaranteeG1IdempotentSettleAcrossRestart(t *testing.T) {
	path, r := policyFixture(t)
	if afterCall(t, r).Terminate {
		t.Fatal("admission denied")
	}
	event := pluginapi.UsageRecord{AttemptID: r.AttemptID, RequestID: "req-1", Provider: "p", Model: "m", RequestedAt: time.Unix(1_700_000_000, 0), Detail: pluginapi.UsageDetail{InputTokens: 10, OutputTokens: 5}}
	if err := settle(event); err != nil {
		t.Fatal(err)
	}
	closeLedgerDBs()
	if err := settle(event); err != nil {
		t.Fatal(err)
	}
	if n := scalar(t, path, `SELECT count(*) FROM usage_records WHERE attempt_id = ?`, r.AttemptID); n != "1" {
		t.Fatalf("usage rows %s", n)
	}
	if n := scalar(t, path, `SELECT records FROM usage_rollups WHERE dimension = 'total'`); n != "1" {
		t.Fatalf("rollup records %s", n)
	}
	// 10*0.001 + 5*0.002 = 0.02, added exactly once.
	if got := scalar(t, path, `SELECT actual_usd FROM attempts WHERE attempt_id = ?`, r.AttemptID); got != "0.02" {
		t.Fatalf("actual %s", got)
	}
	if n := scalar(t, path, `SELECT count(*) FROM attempt_events WHERE attempt_id = ?`, r.AttemptID); n != "1" {
		t.Fatalf("events %s", n)
	}
}

// G2: N concurrent admissions against capacity K admit exactly min(N, K).
func TestGuaranteeG2NoDoubleSpend(t *testing.T) {
	const n = 12
	for _, kind := range []string{"usd", "pool"} {
		t.Run(kind, func(t *testing.T) {
			var path string
			var r pluginapi.RequestInterceptRequest
			k := 3
			if kind == "usd" {
				path, r = policyFixture(t) // limit 0.3, charge 0.1
			} else {
				path, r = configuredPoolFixture(t, int64(k))
			}
			var wg sync.WaitGroup
			admitted := make(chan string, n)
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					c := r
					c.AttemptID = fmt.Sprintf("g2-%d", i)
					b, _ := json.Marshal(c)
					raw, err := handleMethod(pluginabi.MethodRequestInterceptAfter, b)
					if err != nil {
						t.Error(err)
						return
					}
					var e pluginabi.Envelope
					_ = json.Unmarshal(raw, &e)
					var res pluginapi.RequestInterceptResponse
					_ = json.Unmarshal(e.Result, &res)
					if e.OK && !res.Terminate {
						admitted <- c.AttemptID
					}
				}(i)
			}
			wg.Wait()
			close(admitted)
			var ids []string
			for id := range admitted {
				ids = append(ids, id)
			}
			if len(ids) != k {
				t.Fatalf("admitted %d, want %d", len(ids), k)
			}
			if got := scalar(t, path, `SELECT count(*) FROM attempts`); got != fmt.Sprint(k) {
				t.Fatalf("attempt rows %s", got)
			}
			if kind == "usd" {
				if got := scalar(t, path, `SELECT spent_usd FROM users WHERE id = 'u'`); got != "0.3" {
					t.Fatalf("spent %s", got)
				}
			} else if got := scalar(t, path, `SELECT consumed FROM pool_windows WHERE pool = 'p'`); got != fmt.Sprint(k) {
				t.Fatalf("pool consumed %s", got)
			}
			before := ledgerDump(t, path)
			dup := r
			dup.AttemptID = ids[0]
			res := afterCall(t, dup)
			if !res.Terminate || !strings.Contains(string(res.ResponseBody), "duplicate") {
				t.Fatalf("duplicate attempt not rejected: %#v %s", res, res.ResponseBody)
			}
			if after := ledgerDump(t, path); string(after) != string(before) {
				t.Fatal("duplicate attempt changed the ledger")
			}
		})
	}
}

// G3: a denial leaves every spend table byte-equal.
func TestGuaranteeG3DenialDoesNotSpend(t *testing.T) {
	for _, kind := range []string{"usd", "pool"} {
		t.Run(kind, func(t *testing.T) {
			var path string
			var r pluginapi.RequestInterceptRequest
			if kind == "usd" {
				path, r = policyFixture(t)
			} else {
				path, r = configuredPoolFixture(t, 2)
			}
			for i := 0; ; i++ {
				r.AttemptID = fmt.Sprintf("g3-%d", i)
				if afterCall(t, r).Terminate {
					break
				}
				if i > 10 {
					t.Fatal("never denied")
				}
			}
			before := tableDump(t, path, spendTables...)
			r.AttemptID = "g3-denied"
			if res := afterCall(t, r); !res.Terminate || res.StatusCode != 429 {
				t.Fatalf("expected 429 denial: %#v", res)
			}
			if after := tableDump(t, path, spendTables...); after != before {
				t.Fatalf("denial spent\nbefore %s\nafter %s", before, after)
			}
		})
	}
}

// G4: facts revealed by a denied request persist; pick never spends.
func TestGuaranteeG4FactsPersistAndPickNeverSpends(t *testing.T) {
	now := int64(1000)
	poolClock(t, &now)
	path, r := policyFixture(t)
	if err := withLedger(path, true, func(l *Ledger) error {
		u := l.Users["u"]
		u.PoolShares = map[string]string{"p": "50"}
		l.Users["u"] = u
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	configState.Lock()
	configState.cfg.Pools = PoolConfig{"p": {Mode: "reported", ReportedMaxAgeSeconds: 60}}
	configState.cfg.Models["alias"] = modelPolicy{Provider: "p", UpstreamModel: "m", PoolOnly: true}
	configState.Unlock()
	r.AuthID = "a"
	r.ProviderPoolAuthIDs = []string{"a"}
	obs := func(remaining string) []pluginapi.ProviderQuotaObservation {
		return []pluginapi.ProviderQuotaObservation{{AuthID: "a", ObservedAt: time.Unix(now, 0), Signals: map[string]string{"x-ratelimit-limit-requests": "100", "x-ratelimit-remaining-requests": remaining, "x-ratelimit-reset-requests": "2000"}}}
	}
	r.ProviderPoolQuota = obs("100")
	if afterCall(t, r).Terminate {
		t.Fatal("baseline denied")
	}
	pick := pluginapi.SchedulerPickRequest{Provider: "p", Model: "alias", Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "a", Provider: "p"}}, ProviderPools: map[string][]pluginapi.ProviderQuotaObservation{"p": r.ProviderPoolQuota}}
	spendBefore := tableDump(t, path, spendTables...)
	for i := 0; i < 3; i++ {
		if e, picked := pickCall(t, r.Principal, pick); !e.OK || picked.AuthID != "a" {
			t.Fatalf("pick failed: %#v %#v", e, picked)
		}
	}
	if after := tableDump(t, path, spendTables...); after != spendBefore {
		t.Fatalf("pick spent\nbefore %s\nafter %s", spendBefore, after)
	}
	// A newer observation reconciles outstanding attempt marks into observed
	// consumption (a fact write). Spending is everything else, plus no new marks.
	nonFactSpend := []string{"users", "pool_windows", "pool_window_users", "credit_account_attempts", "attempts", "attempt_events"}
	spendBefore = tableDump(t, path, nonFactSpend...)
	now++
	r.ProviderPoolQuota = obs("50")
	r.AttemptID = "g4-denied"
	if !afterCall(t, r).Terminate {
		t.Fatal("exhausted share admitted")
	}
	if after := tableDump(t, path, nonFactSpend...); after != spendBefore {
		t.Fatalf("denial spent\nbefore %s\nafter %s", spendBefore, after)
	}
	if n := scalar(t, path, `SELECT count(*) FROM reported_window_attempts`); n != "0" {
		t.Fatalf("denied request marked %s attempt rows", n)
	}
	if got := scalar(t, path, `SELECT remaining FROM reported_windows WHERE provider = 'p' AND auth_id = 'a'`); got != "500000" {
		t.Fatalf("denied request's fact not persisted: remaining %s", got)
	}
	// The same fact is also persisted when only pick observes it.
	now++
	pick.ProviderPools["p"] = obs("40")
	if e, _ := pickCall(t, r.Principal, pick); e.OK {
		t.Fatal("pick admitted exhausted share")
	}
	if got := scalar(t, path, `SELECT remaining FROM reported_windows WHERE provider = 'p' AND auth_id = 'a'`); got != "400000" {
		t.Fatalf("pick fact not persisted: remaining %s", got)
	}
	if after := tableDump(t, path, nonFactSpend...); after != spendBefore {
		t.Fatal("denied pick spent")
	}
	if n := scalar(t, path, `SELECT count(*) FROM reported_window_attempts`); n != "0" {
		t.Fatalf("pick marked %s attempt rows", n)
	}
}

// G5: decimal sums are exact.
func TestGuaranteeG5ExactDecimal(t *testing.T) {
	path, r := policyFixture(t)
	if err := withLedger(path, true, func(l *Ledger) error {
		u := l.Users["u"]
		u.LimitUSD = "1"
		l.Users["u"] = u
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	configState.Lock()
	m := configState.cfg.Models["alias"]
	m.estimateRates = MetricRates{Input: "0.1", Output: "0.2", CacheRead: "0.1", CacheWrite: "0.1", Source: "test"}
	configState.cfg.Models["alias"] = m
	configState.Unlock()
	for i := 0; i < 10; i++ {
		r.AttemptID = fmt.Sprintf("g5-%d", i)
		if res := afterCall(t, r); res.Terminate {
			t.Fatalf("charge %d denied: %s", i, res.ResponseBody)
		}
		if err := settle(pluginapi.UsageRecord{AttemptID: r.AttemptID, RequestID: "e", Provider: "p", Model: "m", Detail: pluginapi.UsageDetail{InputTokens: 1, TokenBreakdown: usage.NewSubsetTokenBreakdown(1, 0, 0, 0, 0, 1)}}); err != nil {
			t.Fatal(err)
		}
	}
	r.AttemptID = "g5-over"
	if !afterCall(t, r).Terminate {
		t.Fatal("eleventh 0.1 charge admitted under limit 1")
	}
	if got := scalar(t, path, `SELECT spent_usd FROM users WHERE id = 'u'`); got != "1" {
		t.Fatalf("ten 0.1 charges = %s", got)
	}
	if got := scalar(t, path, `SELECT tariff_usd FROM usage_rollups WHERE dimension = 'total'`); got != "1" {
		t.Fatalf("tariff rollup %s", got)
	}
	sum := new(big.Rat)
	db := scalar(t, path, `SELECT group_concat(estimated_usd, ' ') FROM usage_records`)
	for _, s := range strings.Fields(db) {
		v, err := usd(s)
		if err != nil {
			t.Fatal(err)
		}
		sum.Add(sum, v)
	}
	if usdString(sum) != "1" {
		t.Fatalf("raw estimates sum %s", usdString(sum))
	}
	if got := scalar(t, path, `SELECT estimate_usd FROM usage_rollups WHERE dimension = 'total'`); got != usdString(sum) {
		t.Fatalf("estimate rollup %s != exact raw sum %s", got, usdString(sum))
	}
}

// TestGuaranteeCLIProcess is a helper child process running one CLI command.
func TestGuaranteeCLIProcess(t *testing.T) {
	args := os.Getenv("TENANT_GUARANTEE_CLI")
	if args == "" {
		t.Skip("helper process")
	}
	if err := runCLI(strings.Split(args, "\x1f")); err != nil {
		t.Fatal(err)
	}
}

func runCLIProcess(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestGuaranteeCLIProcess$", "-test.count=1")
	cmd.Env = append(os.Environ(), "TENANT_GUARANTEE_CLI="+strings.Join(args, "\x1f"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cli %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// G6: separate-process revocation is observed by the first access after 5s.
func TestGuaranteeG6RevocationIsEventual(t *testing.T) {
	now := time.Now()
	policyNow = func() time.Time { return now }
	t.Cleanup(func() { policyNow = time.Now })
	for _, mode := range []string{"quota", "identity"} {
		t.Run(mode, func(t *testing.T) {
			path, r := policyFixture(t)
			if mode == "identity" {
				configState.Lock()
				configState.cfg.Mode = "identity"
				configState.cfg.Models = nil
				configState.Unlock()
			}
			bearer := http.Header{"Authorization": {"Bearer test-secret"}}
			pick := pluginapi.SchedulerPickRequest{Provider: "p", Model: "alias", Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "auth", Provider: "p"}}}
			check := func(want bool) {
				t.Helper()
				if got := identityAuthenticate(t, bearer, "/v1/chat/completions").Authenticated; got != want {
					t.Fatalf("auth=%v want %v", got, want)
				}
				e, picked := pickCall(t, r.Principal, pick)
				if got := e.OK && !picked.Reject && picked.AuthID == "auth"; got != want {
					t.Fatalf("pick=%v want %v (%#v)", got, want, picked)
				}
				r.AttemptID = fmt.Sprintf("g6-%v-%d", want, time.Now().UnixNano())
				if got := !afterCall(t, r).Terminate; got != want {
					t.Fatalf("after=%v want %v", got, want)
				}
			}
			check(true)
			runCLIProcess(t, "--state", path, "key-revoke", KeyHash("test-secret"))
			if !identityAuthenticate(t, bearer, "/v1/chat/completions").Authenticated {
				t.Fatal("unexpected pre-refresh revoke")
			}
			now = now.Add(policyRefreshInterval)
			check(false)
		})
	}
}

// G7: an injected commit failure leaves the ledger and observable results unchanged.
func TestGuaranteeG7CommitFailureLeavesNoTrace(t *testing.T) {
	path, r := policyFixture(t)
	injected := errors.New("injected commit failure")
	fail := func() { beforeLedgerCommit = func() error { return injected } }
	t.Cleanup(func() { beforeLedgerCommit = nil })

	before := ledgerDump(t, path)
	fail()
	if res := afterCall(t, r); !res.Terminate {
		t.Fatal("admission reported success despite commit failure")
	}
	beforeLedgerCommit = nil
	if after := ledgerDump(t, path); string(after) != string(before) {
		t.Fatal("failed admission left a trace")
	}
	// The same attempt is admitted normally afterwards (no hidden reservation).
	if res := afterCall(t, r); res.Terminate {
		t.Fatalf("retry denied: %s", res.ResponseBody)
	}
	before = ledgerDump(t, path)
	event := pluginapi.UsageRecord{AttemptID: r.AttemptID, RequestID: "e", Provider: "p", Model: "m", Detail: pluginapi.UsageDetail{InputTokens: 1}}
	fail()
	if err := settle(event); !errors.Is(err, injected) {
		t.Fatalf("settle error %v", err)
	}
	beforeLedgerCommit = nil
	if after := ledgerDump(t, path); string(after) != string(before) {
		t.Fatal("failed settle left a trace")
	}
	if err := settle(event); err != nil {
		t.Fatal(err)
	}
	if n := scalar(t, path, `SELECT count(*) FROM usage_records`); n != "1" {
		t.Fatalf("usage rows %s", n)
	}
	// A failed CLI mutation is also invisible.
	before = ledgerDump(t, path)
	fail()
	if err := runCLI([]string{"--state", path, "user-disable", "u"}); !errors.Is(err, injected) {
		t.Fatalf("cli error %v", err)
	}
	beforeLedgerCommit = nil
	if after := ledgerDump(t, path); string(after) != string(before) {
		t.Fatal("failed CLI mutation left a trace")
	}
}
