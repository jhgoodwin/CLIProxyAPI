//go:build linux && cgo

package main

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// ---- Quick win 1: identity payload walk runs outside the write transaction ----

func TestIdentityPayloadWalkDoesNotHoldWriter(t *testing.T) {
	path, r := identityFixture(t)
	// A large media body, still classified as unsupported.
	big := bytes.Repeat([]byte(`{"type":"text","text":"xxxxxxxxxxxxxxxx"},`), 50000)
	r.Body = append(append([]byte(`{"messages":[{"content":[`), big...), []byte(`{"type":"input_image"}]}]}`)...)
	inWalk, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	payloadWalkHook = func() { once.Do(func() { close(inWalk); <-release }) }
	t.Cleanup(func() { payloadWalkHook = nil })
	done := make(chan pluginapi.RequestInterceptResponse, 1)
	go func() { done <- invokePolicy(t, pluginabi.MethodRequestInterceptAfter, r) }()
	<-inWalk
	// The after-call is paused inside the walk. A writer must still commit.
	writerDone := make(chan error, 1)
	go func() {
		writerDone <- withLedger(path, true, func(l *Ledger) error {
			l.putAttempt("concurrent-writer", Debit{User: "u", AmountUSD: "0", Settled: true})
			return nil
		})
	}()
	select {
	case err := <-writerDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("writer blocked while the payload walk was running")
	}
	close(release)
	if got := <-done; got.Terminate {
		t.Fatalf("after rejected: %s", got.ResponseBody)
	}
	payloadWalkHook = nil
	if err := withLedger(path, false, func(l *Ledger) error {
		d, ok := testAttempt(t, l, r.AttemptID)
		if !ok || !d.EstimateRates.Unsupported || !strings.Contains(d.EstimateRates.Source, "media or non-generation") {
			t.Fatalf("media attribution changed: %#v", d)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Text on a generation path stays supported.
	r.AttemptID = "text"
	r.Body = []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
	if invokePolicy(t, pluginabi.MethodRequestInterceptAfter, r).Terminate {
		t.Fatal("text rejected")
	}
	if err := withLedger(path, false, func(l *Ledger) error {
		if d, _ := testAttempt(t, l, "text"); d.EstimateRates.Unsupported {
			t.Fatalf("text marked unsupported: %#v", d)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// ---- Quick win 2: identity pick is read-only ----

// holdWriter takes the database write lock from an independent connection.
func holdWriter(t *testing.T, path string) func() {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=rw&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		if errRollback := tx.Rollback(); errRollback != nil {
			t.Error(errRollback)
		}
		if errClose := db.Close(); errClose != nil {
			t.Error(errClose)
		}
	}
}

func TestIdentityPickIsReadOnly(t *testing.T) {
	path, r := identityFixture(t)
	pick := pluginapi.SchedulerPickRequest{Provider: "p", Candidates: []pluginapi.SchedulerAuthCandidate{{ID: "auth", Provider: "p"}}}
	pickCall(t, r.Principal, pick) // open cached handles
	before := ledgerDump(t, path)
	release := holdWriter(t, path)
	done := make(chan bool, 1)
	go func() {
		e, picked := pickCall(t, r.Principal, pick)
		done <- e.OK && picked.AuthID == "auth"
	}()
	select {
	case ok := <-done:
		release()
		if !ok {
			t.Fatal("identity pick failed")
		}
	case <-time.After(5 * time.Second):
		release()
		<-done
		t.Fatal("identity pick waited for the writer")
	}
	if after := ledgerDump(t, path); string(after) != string(before) {
		t.Fatal("identity pick wrote")
	}
}

// ---- Quick win 3: quota_reset_audit is not per-transaction state ----

func TestResetAuditIsNotLoadedStateAndIsQueryable(t *testing.T) {
	for _, table := range stateTables {
		if table.name == "quota_reset_audit" {
			t.Fatal("quota_reset_audit is still loaded per transaction")
		}
	}
	now := time.Unix(2_000_000_000, 0)
	oldNow := poolNow
	poolNow = func() time.Time { return now }
	t.Cleanup(func() { poolNow = oldNow })
	path := privateLedgerPath(t)
	l := emptyLedger()
	l.CreditPools["codex"] = CreditPoolState{Accounts: map[string]CreditAccountState{
		"good":  {ObservedAt: now.Add(-time.Hour), Capacity: "100", Remaining: "60", Users: map[string]string{"alice": "40"}},
		"stale": {ObservedAt: now.Add(-48 * time.Hour), Capacity: "100", Remaining: "60", Users: map[string]string{"alice": "40"}},
	}}
	writeTestLedger(t, path, l)
	// A failed reset is all-or-nothing: no audit row, no state change.
	before := ledgerDump(t, path)
	if err := runCLI([]string{"--state", path, "quota-reset", "credits", "codex", "reason"}); err == nil {
		t.Fatal("stale reset accepted")
	}
	if after := ledgerDump(t, path); string(after) != string(before) {
		t.Fatal("failed reset left a trace")
	}
	if err := runCLI([]string{"--state", path, "quota-reset", "credits", "codex", "first reset", "good"}); err != nil {
		t.Fatal(err)
	}
	if err := runCLI([]string{"--state", path, "quota-reset", "credits", "codex", "second reset", "good"}); err != nil {
		t.Fatal(err)
	}
	// An injected commit failure after the INSERT also leaves no row.
	beforeLedgerCommit = func() error { return io.ErrUnexpectedEOF }
	err := runCLI([]string{"--state", path, "quota-reset", "credits", "codex", "lost reset", "good"})
	beforeLedgerCommit = nil
	if err == nil {
		t.Fatal("commit failure ignored")
	}
	out := captureStdout(t, func() error { return runCLI([]string{"--state", path, "quota-audit"}) })
	var audit []QuotaResetAudit
	if err = json.Unmarshal([]byte(out), &audit); err != nil {
		t.Fatalf("quota-audit output %q: %v", out, err)
	}
	if len(audit) != 2 || audit[0].Reason != "first reset" || audit[1].Reason != "second reset" || audit[0].AuthID != "good" || !audit[0].Timestamp.Equal(now) {
		t.Fatalf("audit %#v", audit)
	}
	// Unrelated transactions do not touch the audit table.
	auditBefore := tableDump(t, path, "quota_reset_audit")
	if err = withLedger(path, true, func(l *Ledger) error { l.Users["x"] = User{LimitUSD: "0", SpentUSD: "0"}; return nil }); err != nil {
		t.Fatal(err)
	}
	if after := tableDump(t, path, "quota_reset_audit"); after != auditBefore {
		t.Fatal("audit changed by unrelated transaction")
	}
}

func captureStdout(t *testing.T, fn func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	errFn := fn()
	os.Stdout = old
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	if errFn != nil {
		t.Fatal(errFn)
	}
	return string(b)
}

// ---- Phase 2: scope column, keyed lookups, migration ----

// TestKeyScopeColumnPinsCallerScope fails if the host's caller-scope domain
// changes; the stored column would then need a re-backfill migration.
func TestKeyScopeColumnPinsCallerScope(t *testing.T) {
	// Literal compatibility vector: SHA-256 key hash, tenant principal, then
	// SHA-256("cli-proxy-api:caller-scope:v1\x00" + principal), hex encoded.
	// Do not derive the expected values with the implementation under test:
	// changing the host domain or algorithm requires a scope backfill migration.
	const (
		knownHash      = "9caf06bb4436cdbfa20af9121a626bc1093c4f54b31c0fa937957856135345b6"
		knownPrincipal = "tenant-policy:9caf06bb4436cdbfa20af9121a626bc1093c4f54b31c0fa937957856135345b6"
		knownScope     = "68685e37b68788078586599a7267a6c7e2863c094560217cc891b62f38ba57b8"
	)
	if got := KeyHash("test-secret"); got != knownHash {
		t.Fatalf("key hash compatibility changed: got %q, want %q", got, knownHash)
	}
	if got := principal(knownHash); got != knownPrincipal {
		t.Fatalf("principal compatibility changed: got %q, want %q", got, knownPrincipal)
	}
	if got := session.CallerScope(knownPrincipal); got != knownScope {
		t.Fatalf("caller scope compatibility changed; scope backfill migration required: got %q, want %q", got, knownScope)
	}
	if got := keyScope(knownHash); got != knownScope {
		t.Fatalf("stored key scope compatibility changed: got %q, want %q", got, knownScope)
	}

	path, _ := policyFixture(t)
	if err := runCLI([]string{"--state", path, "user-set", "w", "1", "p"}); err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() error { return runCLI([]string{"--state", path, "key-create", "w", "cli"}) })
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT hash, scope FROM api_keys`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var hash string
		var scope sql.NullString
		if err = rows.Scan(&hash, &scope); err != nil {
			t.Fatal(err)
		}
		if !scope.Valid || scope.String != session.CallerScope(principal(hash)) {
			t.Fatalf("key %s scope %v does not match CallerScope(principal(hash))", hash, scope)
		}
		if hash == knownHash && scope.String != knownScope {
			t.Fatalf("stored compatibility vector scope %q, want %q", scope.String, knownScope)
		}
		n++
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("keys %d", n)
	}
}

func TestFrontendAuthDoesNotLoadState(t *testing.T) {
	_, _ = identityFixture(t)
	identityAuthenticate(t, map[string][]string{"Authorization": {"Bearer test-secret"}}, "/v1/chat/completions") // cold load
	start := readSQLCounts()
	identityAuthenticate(t, map[string][]string{"Authorization": {"Bearer test-secret"}}, "/v1/chat/completions")
	if got := readSQLCounts().sub(start); got.Statements() != 0 || got.Txs != 0 {
		t.Fatalf("auth issued %+v", got)
	}
}

// makeV1Ledger converts a fresh v2 ledger into the v1 layout (no scope column
// or index, user_version 1), byte-for-byte what 92bfe293 created.
func makeV1Ledger(t *testing.T, path string, l *Ledger) {
	t.Helper()
	writeTestLedger(t, path, l)
	closeLedgerDBs()
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP INDEX api_keys_scope`, `ALTER TABLE api_keys DROP COLUMN scope`, `PRAGMA user_version = 1`, `PRAGMA wal_checkpoint(TRUNCATE)`} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
}

func backups(t *testing.T, path string) []string {
	t.Helper()
	m, err := filepath.Glob(path + ".pre-v2-*")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMigrateV1ToV2(t *testing.T) {
	path := privateLedgerPath(t)
	l := emptyLedger()
	l.Users["u"] = User{Providers: []string{"p"}, LimitUSD: "1", SpentUSD: "0"}
	for i := 0; i < 8; i++ {
		l.Keys[KeyHash(fmt.Sprint("secret-", i))] = Key{User: "u", Label: fmt.Sprint("k", i), Revoked: i == 7}
	}
	makeV1Ledger(t, path, l)
	v1 := tableDump(t, path, "users", "attempts", "usage_records")
	if got := scalar(t, path, `PRAGMA user_version`); got != "1" {
		t.Fatalf("fixture version %s", got)
	}
	// Concurrent openers in separate processes: exactly one migrates.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestGuaranteeCLIProcess$", "-test.count=1")
			cmd.Env = append(os.Environ(), "TENANT_GUARANTEE_CLI="+strings.Join([]string{"--state", path, "status"}, "\x1f"))
			if out, err := cmd.CombinedOutput(); err != nil {
				errs <- fmt.Errorf("%v: %s", err, out)
			}
		}()
	}
	// And one in-process opener at the same time.
	if err := withLedger(path, false, func(*Ledger) error { return nil }); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	b := backups(t, path)
	if len(b) != 1 {
		t.Fatalf("backups %v", b)
	}
	if fi, err := os.Stat(b[0]); err != nil || fi.Mode().Perm() != 0600 {
		t.Fatalf("backup mode %v %v", fi, err)
	}
	if got := scalar(t, b[0], `PRAGMA user_version`); got != "1" {
		t.Fatalf("backup version %s", got)
	}
	if got := scalar(t, b[0], `PRAGMA integrity_check`); got != "ok" {
		t.Fatalf("backup integrity %s", got)
	}
	if got := scalar(t, path, `PRAGMA user_version`); got != "2" {
		t.Fatalf("version %s", got)
	}
	if got := scalar(t, path, `PRAGMA integrity_check`); got != "ok" {
		t.Fatalf("integrity %s", got)
	}
	if got := scalar(t, path, `SELECT count(*) FROM api_keys WHERE scope IS NULL`); got != "0" {
		t.Fatalf("unfilled scopes %s", got)
	}
	for i := 0; i < 8; i++ {
		h := KeyHash(fmt.Sprint("secret-", i))
		if got := scalar(t, path, `SELECT scope FROM api_keys WHERE hash = ?`, h); got != session.CallerScope(principal(h)) {
			t.Fatalf("scope for key %d", i)
		}
	}
	if after := tableDump(t, path, "users", "attempts", "usage_records"); after != v1 {
		t.Fatal("migration changed unrelated data")
	}
	// Reopening does not migrate again or create another backup.
	closeLedgerDBs()
	if err := withLedger(path, true, func(*Ledger) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if b2 := backups(t, path); len(b2) != 1 {
		t.Fatalf("second open created backups %v", b2)
	}
	// Lookups work on the migrated ledger.
	configState.Lock()
	configState.cfg = policyConfig{Mode: "identity", State: path}
	configState.Unlock()
	if !identityAuthenticate(t, map[string][]string{"Authorization": {"Bearer secret-0"}}, "/v1/chat/completions").Authenticated {
		t.Fatal("migrated key rejected")
	}
	if identityAuthenticate(t, map[string][]string{"Authorization": {"Bearer secret-7"}}, "/v1/chat/completions").Authenticated {
		t.Fatal("revoked migrated key accepted")
	}
	if err := withLedger(path, false, func(l *Ledger) error {
		id, _, err := userForScope(l, session.CallerScope(principal(KeyHash("secret-1"))))
		if err != nil || id != "u" {
			t.Fatalf("scope lookup %q %v", id, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationIsIdempotentAndBackupNeverOverwrites(t *testing.T) {
	path := privateLedgerPath(t)
	l := emptyLedger()
	l.Users["u"] = User{Providers: []string{"p"}, LimitUSD: "1", SpentUSD: "0"}
	l.Keys[KeyHash("a")] = Key{User: "u"}
	makeV1Ledger(t, path, l)
	// Running the migration body twice yields the same result.
	db, err := sql.Open("sqlite", ledgerDSN(path, true))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for i := 0; i < 2; i++ {
		tx, errBegin := db.Begin()
		if errBegin != nil {
			t.Fatal(errBegin)
		}
		if err = applyV2Migration(tx); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	// A backup name collision fails instead of overwriting.
	fixed := time.Unix(1_900_000_000, 0)
	oldNow := ledgerNow
	ledgerNow = func() time.Time { return fixed }
	t.Cleanup(func() { ledgerNow = oldNow })
	name, err := backupLedger(path, db, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = backupLedger(path, db, "test"); err == nil {
		t.Fatalf("backup %s overwritten", name)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, path, `SELECT scope FROM api_keys`); got != keyScope(KeyHash("a")) {
		t.Fatal("scope not filled")
	}
}

func TestUnknownSchemaVersionRefused(t *testing.T) {
	path, _ := policyFixture(t)
	closeLedgerDBs()
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`PRAGMA user_version = 3`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = withLedger(path, false, func(*Ledger) error { return nil }); err == nil || !strings.Contains(err.Error(), "unsupported ledger schema version 3") {
		t.Fatalf("v3 accepted: %v", err)
	}
}
