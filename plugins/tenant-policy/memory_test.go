//go:build linux && cgo

package main

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func externalSQL(t *testing.T, path, q string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", ledgerDSN(path, true))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func TestWorkingRefreshAndAccountingInterleave(t *testing.T) {
	path, r := policyFixture(t)
	now := time.Now()
	policyNow = func() time.Time { return now }
	t.Cleanup(func() { policyNow = time.Now })
	if _, ok, err := activeKeyUser(path, KeyHash("test-secret")); err != nil || !ok {
		t.Fatalf("warm %v %v", ok, err)
	}
	// CLI allowance change after the server has loaded: mutation must reload even
	// before the read refresh interval, and never overwrite the external field.
	runCLIProcess(t, "--state", path, "user-set", "u", "50", "p")
	if afterCall(t, r).Terminate {
		t.Fatal("admission rejected")
	}
	if got := scalar(t, path, `SELECT limit_usd FROM users WHERE id='u'`); got != "50" {
		t.Fatal(got)
	}
	spent := scalar(t, path, `SELECT spent_usd FROM users WHERE id='u'`)
	runCLIProcess(t, "--state", path, "user-set", "u", "60", "p")
	runCLIProcess(t, "--state", path, "user-disable", "u")
	if _, ok, _ := activeKeyUser(path, KeyHash("test-secret")); !ok {
		t.Fatal("administration unexpectedly immediate")
	}
	now = now.Add(policyRefreshInterval)
	if _, ok, err := activeKeyUser(path, KeyHash("test-secret")); err != nil || ok {
		t.Fatalf("due disable %v %v", ok, err)
	}
	if got := scalar(t, path, `SELECT spent_usd FROM users WHERE id='u'`); got != spent {
		t.Fatalf("accounting lost %s != %s", got, spent)
	}
	if err := withWorking(path, false, func(l *Ledger) error {
		if l.Users["u"].LimitUSD != "60" || l.Users["u"].SpentUSD != spent {
			t.Fatal("refresh lost admin or accounting")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkingFailureDoesNotPublish(t *testing.T) {
	path, r := policyFixture(t)
	if _, _, err := activeKeyUser(path, KeyHash("test-secret")); err != nil {
		t.Fatal(err)
	}
	var before string
	_ = withWorking(path, false, func(l *Ledger) error { before = l.Users["u"].SpentUSD; return nil })
	beforeLedgerCommit = func() error { return errors.New("fail") }
	t.Cleanup(func() { beforeLedgerCommit = nil })
	if !afterCall(t, r).Terminate {
		t.Fatal("failed commit admitted")
	}
	beforeLedgerCommit = nil
	if err := withWorking(path, false, func(l *Ledger) error {
		if l.Users["u"].SpentUSD != before {
			t.Fatal("published failed spend")
		}
		if l.store != nil || len(l.stage.attempts) != 0 {
			t.Fatal("transaction state leaked")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, path, `SELECT spent_usd FROM users WHERE id='u'`); got != before {
		t.Fatal("failed DB spend")
	}
	if afterCall(t, r).Terminate {
		t.Fatal("retry rejected")
	}
}

func TestWorkingRefreshFailureRetainsSnapshot(t *testing.T) {
	path, _ := identityFixture(t)
	now := time.Now()
	policyNow = func() time.Time { return now }
	t.Cleanup(func() { policyNow = time.Now })
	_, _, _ = activeKeyUser(path, KeyHash("test-secret"))
	externalSQL(t, path, `ALTER TABLE user_shares RENAME TO unavailable_shares`)
	now = now.Add(policyRefreshInterval)
	if _, _, err := activeKeyUser(path, KeyHash("test-secret")); err == nil {
		t.Fatal("refresh unexpectedly succeeded")
	}
	externalSQL(t, path, `ALTER TABLE unavailable_shares RENAME TO user_shares`)
	if _, ok, err := activeKeyUser(path, KeyHash("test-secret")); err != nil || !ok {
		t.Fatalf("recovery %v %v", ok, err)
	}
}

func TestWorkingColdAdminSharesMutex(t *testing.T) {
	path, _ := identityFixture(t)
	_, _, _ = activeKeyUser(path, KeyHash("test-secret"))
	if err := withLedger(path, true, func(l *Ledger) error { u := l.Users["u"]; u.Disabled = true; l.Users["u"] = u; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := activeKeyUser(path, KeyHash("test-secret")); err != nil || ok {
		t.Fatalf("cold invalidation %v %v", ok, err)
	}
}

// Optional bounded same-fixture measurement, also usable with the saved phase2
// overlay. Measurement is diagnostic, not a flaky wall-clock assertion.
func TestMemoryFirstMeasurement(t *testing.T) {
	if os.Getenv("TENANT_MEMORY_MEASURE") == "" {
		t.Skip("set TENANT_MEMORY_MEASURE=1 for bounded diagnostic")
	}
	for _, mode := range []string{"identity", "quota"} {
		for _, keys := range []int{10, 8000} {
			t.Run(fmt.Sprintf("%s/%d", mode, keys), func(t *testing.T) {
				var path string
				var r pluginapi.RequestInterceptRequest
				var pick pluginapi.SchedulerPickRequest
				if mode == "identity" {
					path, r = identityFixture(t)
					pick = pluginapi.SchedulerPickRequest{Provider: "p", Model: "m", Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "a", Provider: "p"}}}
				} else {
					r, pick = quotaBudgetFixture(t)
					path = configSnapshot().State
				}
				if err := withLedger(path, true, func(l *Ledger) error {
					for i := 0; i < 9; i++ {
						l.Users[fmt.Sprintf("friend-%d", i)] = l.Users["u"]
					}
					for i := 0; i < keys; i++ {
						l.Keys[fmt.Sprintf("synthetic-%d", i)] = Key{User: fmt.Sprintf("friend-%d", i%9)}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				measureCycle(t, "warm", r, pick)
				samples := make([]time.Duration, 30)
				for i := range samples {
					start := time.Now()
					measureCycle(t, fmt.Sprintf("m-%d", i), r, pick)
					samples[i] = time.Since(start)
				}
				// Insertion sort keeps the benchmark independent of helper internals.
				for i := 1; i < len(samples); i++ {
					for j := i; j > 0 && samples[j] < samples[j-1]; j-- {
						samples[j], samples[j-1] = samples[j-1], samples[j]
					}
				}
				t.Logf("keys=%d full-cycle median=%v", keys, samples[len(samples)/2])
				var baseline *Ledger
				if err := withWorking(path, false, func(l *Ledger) error { baseline = l; return nil }); err != nil {
					t.Fatal(err)
				}
				var mu sync.Mutex
				start := time.Now()
				for i := 0; i < 10000; i++ {
					mu.Lock()
					id, u, err := userForScope(baseline, keyScope(KeyHash("test-secret")))
					if err != nil || id != "u" || !allowed(u, "p") {
						t.Fatal("memory check")
					}
					if _, _, err = authorizeAdmission(baseline, r, modelPolicy{Provider: "p"}, true); err != nil {
						t.Fatal(err)
					}
					mu.Unlock()
				}
				t.Logf("keys=%d actual mutex-memory scope/provider/admission checks=%v/op", keys, time.Since(start)/10000)
				start = time.Now()
				for i := 0; i < 10000; i++ {
					if err := withWorking(path, false, func(l *Ledger) error { _, _, err := userForScope(l, keyScope(KeyHash("test-secret"))); return err }); err != nil {
						t.Fatal(err)
					}
				}
				t.Logf("keys=%d real warm wrapper read/check=%v/op (includes private path stat checks)", keys, time.Since(start)/10000)
			})
		}
	}
}
