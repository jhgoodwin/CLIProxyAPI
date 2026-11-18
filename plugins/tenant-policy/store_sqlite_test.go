//go:build linux && cgo

package main

import (
	"database/sql"
	"fmt"
	"math/big"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func fullStateLedger() *Ledger {
	at := time.Date(2026, 10, 18, 12, 30, 45, 123456789, time.UTC)
	l := emptyLedger()
	l.Users["u"] = User{Providers: []string{"z", "a", "*"}, PoolShares: map[string]string{"codex": "25.5"}, CreditShares: map[string]string{"codex": "10"}, LimitUSD: "12.5", SpentUSD: "0.125", Disabled: true, OverageBlocked: true}
	l.Users["v"] = User{Providers: []string{"p"}, LimitUSD: "0", SpentUSD: "0"}
	l.Keys["h1"] = Key{User: "u", Label: "label, \"quoted\"\nline", Revoked: true}
	l.Keys["h2"] = Key{User: "v"}
	l.Accounts["team-one"] = AccountAlias{Provider: "codex", AuthID: "auth-1"}
	l.NamedPools["named"] = NamedPoolSnapshot{Provider: "codex", AccountSelectors: []string{"team-*", "solo"}}
	l.PoolMembers["named"] = map[string]bool{"auth-1": true, "auth-2": false}
	l.stage.audit = []QuotaResetAudit{{Timestamp: at, Resource: "credits", Pool: "named", Provider: "codex", AuthID: "auth-1", Reason: "first"}, {Timestamp: at.Add(time.Second), Resource: "renewing", Provider: "codex", Reason: "second"}}
	l.Pools["p"] = PoolWindow{Start: 100, WindowSeconds: 60, Consumed: 7, Users: map[string]int64{"u": 5, "v": 2}}
	l.Pools["q"] = PoolWindow{Start: 1, WindowSeconds: 2, Consumed: 0}
	l.ReportedPools["codex"] = ReportedPoolState{
		Accounts: map[string]ReportedAccountState{
			"auth-1": {ObservedAt: at, PendingUser: "u", Windows: map[string]ReportedWindowState{
				"primary":   {ResetAt: 2000, Capacity: 100000, Remaining: 6500, Users: map[string]int64{"u": 35}, Attempts: map[string]int64{"u": 3, "v": 1}},
				"secondary": {ResetAt: 3000, Capacity: 10, Remaining: 10, Attempts: map[string]int64{}},
			}},
			"auth-2": {},
		},
		Seeds: map[string]ReportedQuotaSeed{"auth-1": {ObservedAt: at, Signals: map[string]string{"x-used": "20", "x-reset": "1h"}}},
	}
	l.ReportedPools["empty"] = ReportedPoolState{}
	l.CreditPools["codex"] = CreditPoolState{Accounts: map[string]CreditAccountState{
		"auth-1": {Attempts: map[string]int64{"u": 2}, ObservedAt: at, Capacity: "62500", Remaining: "100.5", PendingUser: "v", Users: map[string]string{"u": "1.25"}},
		"auth-2": {Capacity: "0", Remaining: "0", Attempts: map[string]int64{}},
	}}
	l.CreditPools["none"] = CreditPoolState{}
	return l
}

// comparableState erases nil-versus-empty differences that the structs never rely on.
func comparableState(l *Ledger) string {
	audit, err := l.resetAudit()
	if err != nil {
		return err.Error()
	}
	b, _ := json.Marshal(struct {
		*Ledger
		Audit []QuotaResetAudit
	}{l, audit})
	return string(b)
}

func TestSQLiteRoundTripEveryStateTable(t *testing.T) {
	path := privateLedgerPath(t)
	want := fullStateLedger()
	writeTestLedger(t, path, cloneLedger(want))
	for _, table := range stateTables {
		if err := withLedger(path, false, func(l *Ledger) error {
			var n int
			if err := l.store.QueryRow(`SELECT count(*) FROM ` + table.name).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				t.Errorf("table %s has no rows", table.name)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(stage string) {
		t.Helper()
		if err := withLedger(path, false, func(l *Ledger) error {
			if got := comparableState(l); got != comparableState(want) {
				t.Fatalf("%s round trip\n got %s\nwant %s", stage, got, comparableState(want))
			}
			// Nil versus empty Attempts is semantic (legacy pending user attribution).
			if l.ReportedPools["codex"].Accounts["auth-1"].Windows["secondary"].Attempts == nil || l.CreditPools["codex"].Accounts["auth-2"].Attempts == nil {
				t.Fatal("empty attempt maps lost")
			}
			if l.ReportedPools["codex"].Accounts["auth-1"].Windows["primary"].Users == nil || l.Pools["q"].Users != nil {
				t.Fatal("window users changed")
			}
			if !reflect.DeepEqual(l.Users["u"].Providers, []string{"z", "a", "*"}) {
				t.Fatal("provider order lost")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	check("create")
	// Mutate every table through withLedger and verify the diff persists.
	edit := func(l *Ledger) {
		u := l.Users["u"]
		u.Providers = []string{"a"}
		delete(u.PoolShares, "codex")
		u.CreditShares["other"] = "5"
		u.SpentUSD = "1"
		l.Users["u"] = u
		delete(l.Users, "v")
		l.Users["w"] = User{Providers: []string{"x"}, LimitUSD: "1", SpentUSD: "0"}
		delete(l.Keys, "h2")
		l.Keys["h3"] = Key{User: "w", Label: "new"}
		l.Accounts["team-two"] = AccountAlias{Provider: "codex", AuthID: "auth-2"}
		l.NamedPools["named"] = NamedPoolSnapshot{Provider: "codex", AccountSelectors: []string{"solo"}}
		l.PoolMembers["named"]["auth-3"] = true
		delete(l.PoolMembers["named"], "auth-2")
		if err := appendResetAudit(l, QuotaResetAudit{Resource: "credits", Provider: "codex", Reason: "third"}); err != nil {
			panic(err)
		}
		l.Pools["p"].Users["u"] = 99
		delete(l.Pools, "q")
		rp := l.ReportedPools["codex"]
		w := rp.Accounts["auth-1"].Windows["primary"]
		w.Remaining = 1
		w.Attempts = nil
		rp.Accounts["auth-1"].Windows["primary"] = w
		delete(rp.Accounts["auth-1"].Windows, "secondary")
		delete(rp.Accounts, "auth-2")
		rp.Seeds["auth-1"].Signals["x-new"] = "1"
		delete(rp.Seeds["auth-1"].Signals, "x-used")
		delete(l.ReportedPools, "empty")
		cp := l.CreditPools["codex"]
		a := cp.Accounts["auth-1"]
		a.Users["v"] = "2"
		a.Attempts = map[string]int64{}
		cp.Accounts["auth-1"] = a
		delete(cp.Accounts, "auth-2")
		delete(l.CreditPools, "none")
	}
	edit(want)
	if err := withLedger(path, true, func(l *Ledger) error { edit(l); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := withLedger(path, false, func(l *Ledger) error {
		if got := comparableState(l); got != comparableState(want) {
			t.Fatalf("diff round trip\n got %s\nwant %s", got, comparableState(want))
		}
		if l.ReportedPools["codex"].Accounts["auth-1"].Windows["primary"].Attempts != nil || l.CreditPools["codex"].Accounts["auth-1"].Attempts == nil {
			t.Fatal("attempt map nil-ness not persisted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteHistoryRoundTripAndRollback(t *testing.T) {
	path := privateLedgerPath(t)
	writeTestLedger(t, path, fullStateLedger())
	in := int64(10)
	est := "0.5"
	m := UsageMetric{AttemptID: "a1", RecordID: "r1", User: "u", KeyHash: "h1", Provider: "codex", Model: "m", RequestedAt: time.Date(2026, 1, 2, 3, 4, 5, 6, time.FixedZone("x", 8*3600)), Quality: "complete", Input: &in, EstimatedUSD: &est, PriceSource: "src", Reported: pluginapi.UsageDetail{InputTokens: 10, TotalTokens: 10}}
	d := Debit{User: "u", KeyHash: "h1", Provider: "codex", Model: "m", AmountUSD: "0.25", InputUSD: "0.001", OutputUSD: "0.002", Events: map[string]bool{"e1": true}, EstimateRates: MetricRates{Input: "1", Output: "2", CacheRead: "3", CacheWrite: "4", Source: "s", Unsupported: true}}
	if err := withLedger(path, true, func(l *Ledger) error {
		l.putAttempt("a1", d)
		l.putUsage(m)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A failed callback must not persist staged history.
	if err := withLedger(path, true, func(l *Ledger) error {
		l.putAttempt("a2", d)
		return os.ErrInvalid
	}); err == nil {
		t.Fatal("callback error lost")
	}
	if err := withLedger(path, false, func(l *Ledger) error {
		got, ok := testAttempt(t, l, "a1")
		if !ok || !reflect.DeepEqual(got, d) {
			t.Fatalf("attempt %#v", got)
		}
		if _, ok := testAttempt(t, l, "a2"); ok {
			t.Fatal("rolled back attempt persisted")
		}
		rows := testMetricRows(t, l)
		if len(rows) != 1 || !rows[0].RequestedAt.Equal(m.RequestedAt) || *rows[0].Input != 10 || rows[0].Output != nil || *rows[0].EstimatedUSD != "0.5" || rows[0].BilledUSD != nil || rows[0].Reported != m.Reported {
			t.Fatalf("usage %#v", rows)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNonSQLiteLedgerRejected(t *testing.T) {
	path := privateLedgerPath(t)
	if err := os.WriteFile(path, []byte(`{"users":{},"keys":{},"debits":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	err := withLedger(path, false, func(*Ledger) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "migrate-json") {
		t.Fatalf("legacy JSON ledger accepted or unclear error: %v", err)
	}
	missing := filepath.Join(filepath.Dir(path), "missing.db")
	if err = withLedger(missing, true, func(*Ledger) error { return nil }); err == nil {
		t.Fatal("missing ledger accepted")
	}
	if _, errStat := os.Stat(missing); !os.IsNotExist(errStat) {
		t.Fatal("request path created a ledger")
	}
	if err = runCLI([]string{"--state", path, "init"}); err == nil {
		t.Fatal("init replaced an existing file")
	}
}

func TestReadTransactionDoesNotWrite(t *testing.T) {
	path := privateLedgerPath(t)
	writeTestLedger(t, path, fullStateLedger())
	before := ledgerDump(t, path)
	err := withLedger(path, false, func(l *Ledger) error {
		u := l.Users["u"]
		u.SpentUSD = "999"
		l.Users["u"] = u
		l.putAttempt("read-only", Debit{User: "u", AmountUSD: "1"})
		l.putUsage(UsageMetric{AttemptID: "read-only", RecordID: "r"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if after := ledgerDump(t, path); string(after) != string(before) {
		t.Fatal("read transaction wrote")
	}
	// The reader connection itself refuses writes.
	h, errOpen := openLedgerDB(path, mustStat(t, path))
	if errOpen != nil {
		t.Fatal(errOpen)
	}
	if _, err = h.read.Exec(`UPDATE users SET spent_usd = '1'`); err == nil {
		t.Fatal("reader connection accepted a write")
	}
}

func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// TestLedgerWriterProcess is a helper child process for the cross-process test.
func TestLedgerWriterProcess(t *testing.T) {
	path := os.Getenv("TENANT_LEDGER_WRITER")
	if path == "" {
		t.Skip("helper process")
	}
	n, _ := strconv.Atoi(os.Getenv("TENANT_LEDGER_WRITES"))
	for i := 0; i < n; i++ {
		if err := withLedger(path, true, func(l *Ledger) error {
			u := l.Users["u"]
			amount, err := usd(u.SpentUSD)
			if err != nil {
				return err
			}
			u.SpentUSD = usdString(amount.Add(amount, big.NewRat(1, 4)))
			l.Users["u"] = u
			l.putAttempt(fmt.Sprintf("%d-%d", os.Getpid(), i), Debit{User: "u", AmountUSD: "0.25"})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLedgerCrossProcessWriters(t *testing.T) {
	path := privateLedgerPath(t)
	writeTestLedgerJSON(t, path, `{"users":{"u":{"providers":["p"],"limit_usd":"10","spent_usd":"0"}},"keys":{}}`)
	const procs, writes, inproc = 4, 25, 4
	var wg sync.WaitGroup
	errs := make(chan error, procs+inproc)
	for i := 0; i < procs; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestLedgerWriterProcess$")
			cmd.Env = append(os.Environ(), "TENANT_LEDGER_WRITER="+path, "TENANT_LEDGER_WRITES="+strconv.Itoa(writes))
			if out, err := cmd.CombinedOutput(); err != nil {
				errs <- fmt.Errorf("%v: %s", err, out)
			}
		}()
	}
	// The in-process (plugin-style) writer runs concurrently with the CLI processes.
	for i := 0; i < inproc; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < writes; j++ {
				if err := withLedger(path, true, func(l *Ledger) error {
					u := l.Users["u"]
					amount, _ := usd(u.SpentUSD)
					u.SpentUSD = usdString(amount.Add(amount, big.NewRat(1, 4)))
					l.Users["u"] = u
					l.putAttempt(fmt.Sprintf("in-%d-%d", i, j), Debit{User: "u", AmountUSD: "0.25"})
					return nil
				}); err != nil {
					errs <- err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	total := (procs + inproc) * writes
	if err := withLedger(path, false, func(l *Ledger) error {
		if want := usdString(big.NewRat(int64(total), 4)); l.Users["u"].SpentUSD != want {
			t.Fatalf("spent=%s want %s", l.Users["u"].SpentUSD, want)
		}
		if n := len(testAttempts(t, l)); n != total {
			t.Fatalf("attempts=%d want %d", n, total)
		}
		s := testSummary(t, l)
		if want := usdString(big.NewRat(int64(total), 4)); usdString(&s.Totals[0].Tariff) != want {
			t.Fatalf("tariff rollup %s want %s", usdString(&s.Totals[0].Tariff), want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateJSONMergesHistoryAndNewestPolicy(t *testing.T) {
	dir := filepath.Dir(privateLedgerPath(t))
	old := `{"users":{"u":{"providers":["old"],"limit_usd":"1","spent_usd":"1"},"gone":{"providers":["x"],"limit_usd":"0","spent_usd":"0"}},"keys":{"h":{"user":"u","label":"old"}},
		"debits":{"a1":{"user":"u","amount_usd":"1","key_hash":"h","provider":"p","model":"m"},"shared":{"user":"u","amount_usd":"5","provider":"p","model":"m"}},
		"metrics":{"[\"a1\",\"r1\"]":{"attempt_id":"a1","record_id":"r1","user":"u","key_hash":"h","provider":"p","model":"m","requested_at":"2026-10-01T10:00:00Z","quality":"complete","input_tokens":5,"output_tokens":1,"cache_hit_tokens":0,"cache_miss_tokens":5,"cache_creation_tokens":0,"estimated_api_equivalent_usd":"0.1"},
		"[\"shared\",\"r\"]":{"attempt_id":"shared","record_id":"r","user":"u","provider":"p","model":"old","requested_at":"2026-10-01T11:00:00Z","quality":"not reported"}}}`
	live := `{"users":{"u":{"providers":["new","*"],"limit_usd":"2","spent_usd":"3","pool_shares":{"p":"50"}}},"keys":{"h":{"user":"u","label":"new","revoked":true}},
		"pools":{"p":{"start":1,"window_seconds":60,"consumed":1,"users":{"u":1}}},
		"debits":{"a2":{"user":"u","amount_usd":"2","provider":"p","model":"m","events":{"e":true}},"shared":{"user":"u","amount_usd":"7","provider":"p","model":"m"}},
		"metrics":{"[\"a2\",\"r2\"]":{"attempt_id":"a2","record_id":"r2","user":"u","provider":"p","model":"m","requested_at":"2026-10-02T10:00:00+08:00","failed":true,"quality":"complete"},
		"[\"shared\",\"r\"]":{"attempt_id":"shared","record_id":"r","user":"u","provider":"p","model":"new","requested_at":"2026-10-01T11:00:00Z","quality":"not reported"}}}`
	a, b := filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")
	for p, doc := range map[string]string{a: old, b: live} {
		if err := os.WriteFile(p, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(dir, "ledger.db")
	t.Cleanup(closeLedgerDBs)
	if err := runCLI([]string{"--state", target, "migrate-json", a, b}); err != nil {
		t.Fatal(err)
	}
	if err := runCLI([]string{"--state", target, "migrate-json", a, b}); err == nil {
		t.Fatal("migration replaced an existing ledger")
	}
	if fi := mustStat(t, target); fi.Mode().Perm() != 0600 {
		t.Fatalf("mode %o", fi.Mode().Perm())
	}
	if err := withLedger(target, false, func(l *Ledger) error {
		if len(l.Users) != 1 || !reflect.DeepEqual(l.Users["u"].Providers, []string{"new", "*"}) || l.Users["u"].SpentUSD != "3" || l.Users["u"].PoolShares["p"] != "50" {
			t.Fatalf("policy state not from newest source: %#v", l.Users)
		}
		if k := l.Keys["h"]; k.Label != "new" || !k.Revoked || l.Pools["p"].Users["u"] != 1 {
			t.Fatalf("keys/pools %#v %#v", l.Keys, l.Pools)
		}
		attempts := testAttempts(t, l)
		if len(attempts) != 3 || attempts["shared"].AmountUSD != "7" || !attempts["a2"].Events["e"] || attempts["a1"].AmountUSD != "1" {
			t.Fatalf("attempt union %#v", attempts)
		}
		rows := testMetricRows(t, l)
		if len(rows) != 3 || rows[0].AttemptID != "a1" || rows[1].Model != "new" || rows[2].AttemptID != "a2" {
			t.Fatalf("usage union/order %#v", rows)
		}
		s := testSummary(t, l)
		if s.Totals[0].Records != 3 || s.Totals[0].Failed != 1 || usdString(&s.Totals[0].Tariff) != "10" || usdString(&s.Totals[0].Estimate) != "0.1" {
			t.Fatalf("rollup totals %+v", s.Totals[0])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// recomputeSummary is the former full-history dashboardSummary, kept as an oracle.
func recomputeSummary(l *Ledger, attempts map[string]Debit, metrics []UsageMetric) map[string]string {
	out := map[string]string{}
	rows := memRollups{}
	for _, m := range metrics {
		_ = applyRollups(rows, usageRollups(m))
	}
	for _, d := range attempts {
		_ = applyRollups(rows, attemptTariffRollups(d, 1))
	}
	// Express both sides through the same rendering so formats match exactly.
	for k, r := range rows {
		out[k[0]+"/"+k[1]] = fmt.Sprintf("%d %d %d %d %d %d %d %d %d %s %s", r.Records, r.Failed, r.UnknownUsage, r.UnknownEstimate, r.Input, r.Output, r.Hit, r.Miss, r.Creation, usdString(&r.Estimate), usdString(&r.Tariff))
	}
	_ = l
	return out
}

// independentRecompute is a direct transcription of the legacy dashboard loop.
func independentRecompute(attempts map[string]Debit, metrics []UsageMetric) map[string]string {
	type acc struct {
		records, failed, unknownUsage, unknownEstimate int
		in, out, hit, miss, creation                   big.Int
		est, tariff                                    big.Rat
	}
	groups := map[string]*acc{}
	get := func(k string) *acc {
		if groups[k] == nil {
			groups[k] = &acc{}
		}
		return groups[k]
	}
	unk := func(s string) string {
		if s == "" {
			return "unknown"
		}
		return s
	}
	for _, m := range metrics {
		day := "unknown"
		if !m.RequestedAt.IsZero() {
			day = m.RequestedAt.UTC().Format("2006-01-02")
		}
		for _, k := range []string{"total/", "user/" + unk(m.User), "key/" + unk(m.KeyHash), "provider/" + unk(m.Provider), "model/" + unk(m.Model), "day/" + day} {
			t := get(k)
			t.records++
			if m.Failed {
				t.failed++
			}
			if m.Input == nil || m.Output == nil || m.CacheHit == nil || m.CacheMiss == nil || m.CacheCreation == nil {
				t.unknownUsage++
			}
			for _, p := range []struct {
				dst *big.Int
				n   *int64
			}{{&t.in, m.Input}, {&t.out, m.Output}, {&t.hit, m.CacheHit}, {&t.miss, m.CacheMiss}, {&t.creation, m.CacheCreation}} {
				if p.n != nil {
					p.dst.Add(p.dst, big.NewInt(*p.n))
				}
			}
			if m.EstimatedUSD == nil {
				t.unknownEstimate++
			} else if v, err := usd(*m.EstimatedUSD); err == nil {
				t.est.Add(&t.est, v)
			}
		}
	}
	for _, d := range attempts {
		amount, err := usd(d.AmountUSD)
		if err != nil {
			continue
		}
		for _, k := range []string{"total/", "user/" + unk(d.User), "key/" + unk(d.KeyHash), "provider/" + unk(d.Provider), "model/" + unk(d.Model)} {
			t := get(k)
			t.tariff.Add(&t.tariff, amount)
		}
	}
	out := map[string]string{}
	for k, t := range groups {
		out[k] = fmt.Sprintf("%d %d %d %d %s %s %s %s %s %s %s", t.records, t.failed, t.unknownUsage, t.unknownEstimate, t.in.String(), t.out.String(), t.hit.String(), t.miss.String(), t.creation.String(), usdString(&t.est), usdString(&t.tariff))
	}
	return out
}

func storedRollups(t *testing.T, l *Ledger) map[string]string {
	t.Helper()
	rows, err := l.rollups()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for k, r := range rows {
		out[k[0]+"/"+k[1]] = fmt.Sprintf("%d %d %d %d %d %d %d %d %d %s %s", r.Records, r.Failed, r.UnknownUsage, r.UnknownEstimate, r.Input, r.Output, r.Hit, r.Miss, r.Creation, usdString(&r.Estimate), usdString(&r.Tariff))
	}
	return out
}

func TestRollupsEqualFullRecompute(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	path := privateLedgerPath(t)
	writeTestLedger(t, path, fullStateLedger())
	pick := func(xs ...string) string { return xs[rng.Intn(len(xs))] }
	optional := func() *int64 {
		if rng.Intn(6) == 0 {
			return nil
		}
		return tokenValue(rng.Int63n(100000))
	}
	amounts := []string{"0", "0.1", "0.000000125", "1.5", "invalid", "3"}
	for batch := 0; batch < 40; batch++ {
		if err := withLedger(path, true, func(l *Ledger) error {
			for i := 0; i < 1+rng.Intn(8); i++ {
				id := fmt.Sprintf("a%d", rng.Intn(120))
				d, found, err := l.attempt(id)
				if err != nil {
					return err
				}
				if !found {
					d = Debit{User: pick("u", "v", ""), KeyHash: pick("h1", "h2", ""), Provider: pick("codex", "p", ""), Model: pick("m1", "m2", "")}
				}
				// Exercise tariff changes on existing attempts too.
				d.AmountUSD = amounts[rng.Intn(len(amounts))]
				l.putAttempt(id, d)
				if rng.Intn(2) == 0 {
					l.putAttempt(id, d) // repeated staging in one transaction
				}
				for j := 0; j < rng.Intn(3); j++ {
					m := UsageMetric{AttemptID: id, RecordID: fmt.Sprintf("r%d", rng.Intn(4)), User: d.User, KeyHash: d.KeyHash, Provider: d.Provider, Model: d.Model, Failed: rng.Intn(5) == 0, Quality: "complete",
						Input: optional(), Output: optional(), CacheHit: optional(), CacheMiss: optional(), CacheCreation: optional()}
					if rng.Intn(5) != 0 {
						m.RequestedAt = time.Date(2026, 10, 1+rng.Intn(5), rng.Intn(24), 0, 0, 0, time.FixedZone("z", (rng.Intn(25)-12)*3600))
					}
					if rng.Intn(3) != 0 {
						s := pick("0.1", "0.000003", "2", "bad")
						m.EstimatedUSD = &s
					}
					exists, err := l.hasUsage(m.AttemptID, m.RecordID)
					if err != nil {
						return err
					}
					if !exists {
						l.putUsage(m)
					}
				}
			}
			if rng.Intn(4) == 0 {
				// Staged (uncommitted) history must also be reflected.
				got, want := storedRollups(t, l), independentRecompute(testAttempts(t, l), testMetricRows(t, l))
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("staged rollups differ\n got %v\nwant %v", got, want)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := withLedger(path, false, func(l *Ledger) error {
		attempts, metrics := testAttempts(t, l), testMetricRows(t, l)
		if len(attempts) < 50 || len(metrics) < 50 {
			t.Fatalf("dataset too small: %d attempts %d records", len(attempts), len(metrics))
		}
		got, want := storedRollups(t, l), independentRecompute(attempts, metrics)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("rollups differ from recompute\n got %v\nwant %v", got, want)
		}
		if oracle := recomputeSummary(l, attempts, metrics); !reflect.DeepEqual(oracle, want) {
			t.Fatal("recompute oracles disagree")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// staleWAL produces a real -wal file from a previous database at path, then
// removes that database, leaving only the sidecar(s) behind.
func staleWAL(t *testing.T, path string) []byte {
	t.Helper()
	if err := runCLI([]string{"--state", path, "init"}); err != nil {
		t.Fatal(err)
	}
	closeLedgerDBs()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=rw&_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for i := 0; i < 50; i++ {
		if _, err = db.Exec(`INSERT INTO api_keys (hash, user_id, label, revoked) VALUES (?, 'stale', '', 0)`, fmt.Sprintf("stale-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	wal, err := os.ReadFile(path + "-wal")
	if err != nil || len(wal) == 0 {
		t.Fatalf("no WAL produced: %v", err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err = os.Remove(name); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	return wal
}

func TestCreateLedgerRefusesStaleSidecars(t *testing.T) {
	dir := filepath.Dir(privateLedgerPath(t))
	legacy := filepath.Join(dir, "legacy.json")
	if err := os.WriteFile(legacy, []byte(`{"users":{"u":{"providers":["*"],"limit_usd":"0","spent_usd":"0"}},"keys":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeLedgerDBs)
	commands := map[string][]string{"init": {"init"}, "migrate-json": {"migrate-json", legacy}}
	for name, args := range commands {
		for _, sidecar := range []string{"-wal", "-shm", "-wal-symlink"} {
			t.Run(name+sidecar, func(t *testing.T) {
				path := filepath.Join(dir, name+sidecar+".db")
				wal := staleWAL(t, path)
				switch sidecar {
				case "-wal":
					if err := os.WriteFile(path+"-wal", wal, 0600); err != nil {
						t.Fatal(err)
					}
				case "-shm":
					if err := os.WriteFile(path+"-shm", make([]byte, 32768), 0600); err != nil {
						t.Fatal(err)
					}
				case "-wal-symlink":
					if err := os.Symlink(filepath.Join(dir, "missing-target"), path+"-wal"); err != nil {
						t.Fatal(err)
					}
				}
				leftover := path + strings.TrimSuffix(sidecar, "-symlink")
				err := runCLI(append([]string{"--state", path}, args...))
				if err == nil || !strings.Contains(err.Error(), leftover) {
					t.Fatalf("stale sidecar accepted or unnamed: %v", err)
				}
				if _, errStat := os.Lstat(path); !os.IsNotExist(errStat) {
					t.Fatal("ledger was created despite stale sidecar")
				}
				if sidecar == "-wal" {
					if after, errRead := os.ReadFile(path + "-wal"); errRead != nil || string(after) != string(wal) {
						t.Fatal("stale sidecar was modified")
					}
				}
				entries, _ := os.ReadDir(dir)
				for _, e := range entries {
					if strings.HasPrefix(e.Name(), ".tenant-ledger-init-") {
						t.Fatalf("temporary build left behind: %s", e.Name())
					}
				}
				// After the operator removes the sidecar, creation succeeds with no foreign data.
				if errRemove := os.Remove(leftover); errRemove != nil {
					t.Fatal(errRemove)
				}
				if err = runCLI(append([]string{"--state", path}, args...)); err != nil {
					t.Fatal(err)
				}
				if err = withLedger(path, false, func(l *Ledger) error {
					for hash := range l.Keys {
						if strings.HasPrefix(hash, "stale-") {
							t.Fatal("stale WAL frames replayed into new ledger")
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
