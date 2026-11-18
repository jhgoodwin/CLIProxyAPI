//go:build linux && cgo

package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/sirupsen/logrus"
	_ "modernc.org/sqlite"
)

// The ledger is a normalized SQLite database. Small policy and quota state is
// loaded into Ledger structs per transaction and persisted as a row diff;
// attempt and usage history is only touched row by row, and usage reports read
// incrementally maintained rollups.
//
// Version 2 adds api_keys.scope, the one-way caller scope of the key's
// principal, so key lookups by scope are indexed (see migrateLedgerV2).
const ledgerSchemaVersion = 2

const ledgerSchema = `
CREATE TABLE users (
	id TEXT PRIMARY KEY,
	limit_usd TEXT NOT NULL,
	spent_usd TEXT NOT NULL,
	disabled INTEGER NOT NULL,
	overage_blocked INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE user_providers (
	user_id TEXT NOT NULL REFERENCES users (id),
	position INTEGER NOT NULL,
	provider TEXT NOT NULL,
	PRIMARY KEY (user_id, position)
) WITHOUT ROWID;
CREATE TABLE user_shares (
	user_id TEXT NOT NULL REFERENCES users (id),
	kind TEXT NOT NULL CHECK (kind IN ('pool', 'credit')),
	provider TEXT NOT NULL,
	percent TEXT NOT NULL,
	PRIMARY KEY (user_id, kind, provider)
) WITHOUT ROWID;
CREATE TABLE api_keys (
	hash TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	label TEXT NOT NULL,
	revoked INTEGER NOT NULL,
	scope TEXT
) WITHOUT ROWID;
CREATE INDEX api_keys_user ON api_keys (user_id);
CREATE UNIQUE INDEX api_keys_scope ON api_keys (scope);
CREATE TABLE account_aliases (
	name TEXT PRIMARY KEY,
	provider TEXT NOT NULL,
	auth_id TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE named_pools (
	name TEXT PRIMARY KEY,
	provider TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE named_pool_selectors (
	pool TEXT NOT NULL REFERENCES named_pools (name),
	position INTEGER NOT NULL,
	selector TEXT NOT NULL,
	PRIMARY KEY (pool, position)
) WITHOUT ROWID;
CREATE TABLE pool_members (
	pool TEXT NOT NULL,
	auth_id TEXT NOT NULL,
	member INTEGER NOT NULL,
	PRIMARY KEY (pool, auth_id)
) WITHOUT ROWID;
CREATE TABLE quota_reset_audit (
	id INTEGER PRIMARY KEY,
	at TEXT NOT NULL,
	resource TEXT NOT NULL,
	pool TEXT NOT NULL,
	provider TEXT NOT NULL,
	auth_id TEXT NOT NULL,
	reason TEXT NOT NULL
);
CREATE TABLE pool_windows (
	pool TEXT PRIMARY KEY,
	start INTEGER NOT NULL,
	window_seconds INTEGER NOT NULL,
	consumed INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE pool_window_users (
	pool TEXT NOT NULL REFERENCES pool_windows (pool),
	user_id TEXT NOT NULL,
	consumed INTEGER NOT NULL,
	PRIMARY KEY (pool, user_id)
) WITHOUT ROWID;
CREATE TABLE reported_pools (
	provider TEXT PRIMARY KEY
) WITHOUT ROWID;
CREATE TABLE reported_accounts (
	provider TEXT NOT NULL REFERENCES reported_pools (provider),
	auth_id TEXT NOT NULL,
	observed_at TEXT NOT NULL,
	pending_user TEXT NOT NULL,
	PRIMARY KEY (provider, auth_id)
) WITHOUT ROWID;
CREATE TABLE reported_windows (
	provider TEXT NOT NULL,
	auth_id TEXT NOT NULL,
	window TEXT NOT NULL,
	reset_at INTEGER NOT NULL,
	capacity INTEGER NOT NULL,
	remaining INTEGER NOT NULL,
	attempts_tracked INTEGER NOT NULL,
	PRIMARY KEY (provider, auth_id, window),
	FOREIGN KEY (provider, auth_id) REFERENCES reported_accounts (provider, auth_id)
) WITHOUT ROWID;
CREATE TABLE reported_window_users (
	provider TEXT NOT NULL,
	auth_id TEXT NOT NULL,
	window TEXT NOT NULL,
	user_id TEXT NOT NULL,
	consumed INTEGER NOT NULL,
	PRIMARY KEY (provider, auth_id, window, user_id),
	FOREIGN KEY (provider, auth_id, window) REFERENCES reported_windows (provider, auth_id, window)
) WITHOUT ROWID;
CREATE TABLE reported_window_attempts (
	provider TEXT NOT NULL,
	auth_id TEXT NOT NULL,
	window TEXT NOT NULL,
	user_id TEXT NOT NULL,
	attempts INTEGER NOT NULL,
	PRIMARY KEY (provider, auth_id, window, user_id),
	FOREIGN KEY (provider, auth_id, window) REFERENCES reported_windows (provider, auth_id, window)
) WITHOUT ROWID;
CREATE TABLE reported_seeds (
	provider TEXT NOT NULL REFERENCES reported_pools (provider),
	auth_id TEXT NOT NULL,
	observed_at TEXT NOT NULL,
	PRIMARY KEY (provider, auth_id)
) WITHOUT ROWID;
CREATE TABLE reported_seed_signals (
	provider TEXT NOT NULL,
	auth_id TEXT NOT NULL,
	name TEXT NOT NULL,
	value TEXT NOT NULL,
	PRIMARY KEY (provider, auth_id, name),
	FOREIGN KEY (provider, auth_id) REFERENCES reported_seeds (provider, auth_id)
) WITHOUT ROWID;
CREATE TABLE credit_pools (
	provider TEXT PRIMARY KEY
) WITHOUT ROWID;
CREATE TABLE credit_accounts (
	provider TEXT NOT NULL REFERENCES credit_pools (provider),
	auth_id TEXT NOT NULL,
	observed_at TEXT NOT NULL,
	capacity TEXT NOT NULL,
	remaining TEXT NOT NULL,
	pending_user TEXT NOT NULL,
	attempts_tracked INTEGER NOT NULL,
	PRIMARY KEY (provider, auth_id)
) WITHOUT ROWID;
CREATE TABLE credit_account_users (
	provider TEXT NOT NULL,
	auth_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	used TEXT NOT NULL,
	PRIMARY KEY (provider, auth_id, user_id),
	FOREIGN KEY (provider, auth_id) REFERENCES credit_accounts (provider, auth_id)
) WITHOUT ROWID;
CREATE TABLE credit_account_attempts (
	provider TEXT NOT NULL,
	auth_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	attempts INTEGER NOT NULL,
	PRIMARY KEY (provider, auth_id, user_id),
	FOREIGN KEY (provider, auth_id) REFERENCES credit_accounts (provider, auth_id)
) WITHOUT ROWID;
CREATE TABLE attempts (
	attempt_id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL,
	key_hash TEXT NOT NULL,
	provider TEXT NOT NULL,
	model TEXT NOT NULL,
	identity_only INTEGER NOT NULL,
	amount_usd TEXT NOT NULL,
	input_usd TEXT NOT NULL,
	output_usd TEXT NOT NULL,
	actual_usd TEXT NOT NULL,
	settled INTEGER NOT NULL,
	rate_input TEXT NOT NULL,
	rate_output TEXT NOT NULL,
	rate_cache_read TEXT NOT NULL,
	rate_cache_write TEXT NOT NULL,
	rate_source TEXT NOT NULL,
	rate_unsupported INTEGER NOT NULL,
	created_at TEXT
);
CREATE TABLE attempt_events (
	attempt_id TEXT NOT NULL REFERENCES attempts (attempt_id),
	request_id TEXT NOT NULL,
	PRIMARY KEY (attempt_id, request_id)
) WITHOUT ROWID;
CREATE TABLE usage_records (
	attempt_id TEXT NOT NULL,
	record_id TEXT NOT NULL,
	user_id TEXT NOT NULL,
	key_hash TEXT NOT NULL,
	provider TEXT NOT NULL,
	model TEXT NOT NULL,
	requested_at TEXT NOT NULL,
	failed INTEGER NOT NULL,
	quality TEXT NOT NULL,
	input_tokens INTEGER,
	output_tokens INTEGER,
	cache_hit_tokens INTEGER,
	cache_miss_tokens INTEGER,
	cache_creation_tokens INTEGER,
	reasoning_tokens INTEGER,
	unclassified_tokens INTEGER,
	estimated_usd TEXT,
	billed_usd TEXT,
	price_source TEXT NOT NULL,
	reported_usage TEXT NOT NULL,
	PRIMARY KEY (attempt_id, record_id)
);
CREATE INDEX usage_records_requested_at ON usage_records (requested_at, attempt_id, record_id);
CREATE TABLE usage_rollups (
	dimension TEXT NOT NULL CHECK (dimension IN ('total', 'user', 'key', 'provider', 'model', 'day')),
	name TEXT NOT NULL,
	records INTEGER NOT NULL,
	failed INTEGER NOT NULL,
	unknown_usage INTEGER NOT NULL,
	unknown_estimate INTEGER NOT NULL,
	input INTEGER NOT NULL,
	output INTEGER NOT NULL,
	cache_hit INTEGER NOT NULL,
	cache_miss INTEGER NOT NULL,
	cache_creation INTEGER NOT NULL,
	tariff_attempts INTEGER NOT NULL,
	estimate_usd TEXT NOT NULL,
	tariff_usd TEXT NOT NULL,
	PRIMARY KEY (dimension, name)
) WITHOUT ROWID;
`

var sqliteHeader = []byte("SQLite format 3\x00")

// beforeLedgerCommit lets tests inject a persistence failure after all writes are staged.
var beforeLedgerCommit func() error

// ledgerTx connects a Ledger to its open transaction for history lookups.
// Every statement goes through it so SQL chattiness stays measurable.
type ledgerTx struct {
	tx *sql.Tx
}

// sqlStats counts SQL statements issued through ledgerTx and ledger
// transactions begun by withLedger. It costs one atomic add per statement.
// sqlTrace is a test-only hook for SQL templates, never arguments.
var sqlTrace func(string)

var sqlStats struct {
	queries, execs, txs atomic.Int64
}

type sqlCounts struct{ Queries, Execs, Txs int64 }

func (c sqlCounts) Statements() int64 { return c.Queries + c.Execs }

func readSQLCounts() sqlCounts {
	return sqlCounts{Queries: sqlStats.queries.Load(), Execs: sqlStats.execs.Load(), Txs: sqlStats.txs.Load()}
}

func (c sqlCounts) sub(o sqlCounts) sqlCounts {
	return sqlCounts{Queries: c.Queries - o.Queries, Execs: c.Execs - o.Execs, Txs: c.Txs - o.Txs}
}

func (t *ledgerTx) Query(query string, args ...any) (*sql.Rows, error) {
	if sqlTrace != nil {
		sqlTrace(query)
	}
	sqlStats.queries.Add(1)
	return t.tx.Query(query, args...)
}

func (t *ledgerTx) QueryRow(query string, args ...any) *sql.Row {
	if sqlTrace != nil {
		sqlTrace(query)
	}
	sqlStats.queries.Add(1)
	return t.tx.QueryRow(query, args...)
}

func (t *ledgerTx) Exec(query string, args ...any) (sql.Result, error) {
	if sqlTrace != nil {
		sqlTrace(query)
	}
	sqlStats.execs.Add(1)
	return t.tx.Exec(query, args...)
}

type ledgerDB struct {
	dev, ino    uint64
	write, read *sql.DB
	mu          sync.Mutex
	conn        *sql.Conn // pinned: data_version is connection-local
	working     *Ledger
	version     int64
	checked     time.Time
}

func (h *ledgerDB) close() {
	if h.conn != nil {
		_ = h.conn.Close()
	}
	for _, db := range []*sql.DB{h.write, h.read} {
		if errClose := db.Close(); errClose != nil {
			logrus.Errorf("close ledger database: %v", errClose)
		}
	}
}

var ledgerDBs = struct {
	sync.Mutex
	m map[string]*ledgerDB
}{m: map[string]*ledgerDB{}}

// closeLedgerDBs releases cached database handles, e.g. on plugin shutdown.
func closeLedgerDBs() {
	ledgerDBs.Lock()
	defer ledgerDBs.Unlock()
	for path, h := range ledgerDBs.m {
		h.close()
		delete(ledgerDBs.m, path)
	}
}

// ledgerDSN never creates a missing file (mode=rw). Writers use BEGIN IMMEDIATE
// so separate processes serialize; readers are query-only.
func ledgerDSN(path string, write bool) string {
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?mode=rw&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(1)"
	if write {
		return dsn + "&_txlock=immediate"
	}
	return dsn + "&_pragma=query_only(1)"
}

// checkLedgerDir enforces a private, real parent directory.
func checkLedgerDir(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("state path must be absolute")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return errors.New("ledger parent must be a real directory")
	}
	if dirInfo.Mode().Perm()&0077 != 0 {
		return errors.New("ledger parent permissions must be 0700")
	}
	return nil
}

func checkLedgerFile(path string) (os.FileInfo, error) {
	if err := checkLedgerDir(path); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("ledger is not initialized; run init")
		}
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, errors.New("ledger must be a regular file")
	}
	if fi.Mode().Perm()&0077 != 0 {
		return nil, errors.New("ledger permissions must be 0600")
	}
	return fi, nil
}

func checkSQLiteHeader(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	header := make([]byte, len(sqliteHeader))
	_, errRead := io.ReadFull(f, header)
	if errClose := f.Close(); errClose != nil {
		logrus.Errorf("close ledger: %v", errClose)
	}
	if errRead != nil || !bytes.Equal(header, sqliteHeader) {
		return errors.New("ledger is not a SQLite database; convert legacy JSON ledgers with: tenant-policy --state NEW.db migrate-json LEGACY.json")
	}
	return nil
}

// openLedgerDB caches handles per path and reopens them if the file was replaced.
func openLedgerDB(path string, fi os.FileInfo) (*ledgerDB, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errors.New("ledger file identity unavailable")
	}
	dev, ino := uint64(st.Dev), uint64(st.Ino)
	ledgerDBs.Lock()
	defer ledgerDBs.Unlock()
	if h := ledgerDBs.m[path]; h != nil {
		if h.dev == dev && h.ino == ino {
			return h, nil
		}
		h.close()
		delete(ledgerDBs.m, path)
	}
	if err := checkSQLiteHeader(path); err != nil {
		return nil, err
	}
	write, err := sql.Open("sqlite", ledgerDSN(path, true))
	if err != nil {
		return nil, err
	}
	// One writer connection serializes in-process writers without busy polling.
	write.SetMaxOpenConns(1)
	read, err := sql.Open("sqlite", ledgerDSN(path, false))
	if err != nil {
		if errClose := write.Close(); errClose != nil {
			logrus.Errorf("close ledger database: %v", errClose)
		}
		return nil, err
	}
	read.SetMaxOpenConns(4)
	h := &ledgerDB{dev: dev, ino: ino, write: write, read: read}
	var version int
	if err = read.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		h.close()
		return nil, fmt.Errorf("open ledger: %w", err)
	}
	if version == 1 {
		if version, err = migrateLedgerV2(path, write); err != nil {
			h.close()
			return nil, fmt.Errorf("migrate ledger to schema v2: %w", err)
		}
	}
	if version != ledgerSchemaVersion {
		h.close()
		if version == 0 {
			return nil, errors.New("ledger is not initialized; run init")
		}
		return nil, fmt.Errorf("unsupported ledger schema version %d", version)
	}
	ledgerDBs.m[path] = h
	return h, nil
}

// withLedger runs fn in one SQLite transaction. Mutating transactions are
// serialized (BEGIN IMMEDIATE) and persist only the changed state rows and
// staged history after fn succeeds; read transactions never write.
func withLedger(path string, mutate bool, fn func(*Ledger) error) error {
	fi, err := checkLedgerFile(path)
	if err != nil {
		return err
	}
	h, err := openLedgerDB(path, fi)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var sqlTx *sql.Tx
	if mutate {
		if h.conn == nil {
			h.conn, err = h.write.Conn(context.Background())
		}
		if err == nil {
			sqlTx, err = h.conn.BeginTx(context.Background(), nil)
		}
	} else {
		sqlTx, err = h.read.Begin()
	}
	if err != nil {
		return fmt.Errorf("begin ledger transaction: %w", err)
	}
	sqlStats.txs.Add(1)
	tx := &ledgerTx{tx: sqlTx}
	committed := false
	defer func() {
		if !committed {
			if errRollback := sqlTx.Rollback(); errRollback != nil && !errors.Is(errRollback, sql.ErrTxDone) {
				logrus.Errorf("roll back ledger transaction: %v", errRollback)
			}
		}
	}()
	working, err := loadLedgerState(tx)
	if err != nil {
		return err
	}
	var before map[string]rowSet
	if mutate {
		before = ledgerRows(working)
	}
	working.store = tx
	if err = fn(working); err != nil {
		return err
	}
	if !mutate {
		return nil
	}
	if err = persistState(tx, before, ledgerRows(working)); err != nil {
		return err
	}
	if err = flushStage(tx, working); err != nil {
		return err
	}
	if beforeLedgerCommit != nil {
		if err = beforeLedgerCommit(); err != nil {
			return err
		}
	}
	if err = sqlTx.Commit(); err != nil {
		return fmt.Errorf("commit ledger: %w", err)
	}
	committed = true
	// Cold administration used the same pinned writer, so data_version does not
	// change. Invalidate explicitly for other in-process callers.
	h.working = nil
	return nil
}

// ---- Schema migration ----

// migrateLedgerV2 upgrades a v1 ledger in place and returns the resulting
// version. Openers serialize on an exclusive flock of the (private) parent
// directory, so only one of them takes the backup and migrates; the others
// then see version 2. The migration itself is one BEGIN IMMEDIATE
// transaction that also excludes any process not using the directory lock.
func migrateLedgerV2(path string, write *sql.DB) (int, error) {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return 0, err
	}
	defer func() {
		if errClose := dir.Close(); errClose != nil {
			logrus.Errorf("close ledger directory: %v", errClose)
		}
	}()
	// Closing dir releases the lock. A directory flock never interferes with
	// SQLite's own POSIX locks on the database file.
	if err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return 0, fmt.Errorf("lock ledger directory: %w", err)
	}
	var version int
	if err = write.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return 0, err
	}
	if version != 1 {
		return version, nil
	}
	backup, err := backupLedger(path, write, "v2")
	if err != nil {
		return 0, err
	}
	logrus.Infof("tenant ledger: backed up schema v1 to %s before migrating to v2", backup)
	tx, err := write.Begin()
	if err != nil {
		return 0, err
	}
	defer func() {
		if errRollback := tx.Rollback(); errRollback != nil && !errors.Is(errRollback, sql.ErrTxDone) {
			logrus.Errorf("roll back ledger migration: %v", errRollback)
		}
	}()
	if err = tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return 0, err
	}
	if version != 1 {
		return version, nil
	}
	if err = applyV2Migration(tx); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return 2, nil
}

// applyV2Migration is idempotent: it adds the scope column and index only when
// missing, fills every missing or stale scope in Go, then sets the version last.
func applyV2Migration(tx *sql.Tx) error {
	var hasScope int
	if err := tx.QueryRow(`SELECT count(*) FROM pragma_table_info('api_keys') WHERE name = 'scope'`).Scan(&hasScope); err != nil {
		return err
	}
	if hasScope == 0 {
		if _, err := tx.Exec(`ALTER TABLE api_keys ADD COLUMN scope TEXT`); err != nil {
			return err
		}
	}
	if err := backfillKeyScopes(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS api_keys_scope ON api_keys (scope)`); err != nil {
		return err
	}
	_, err := tx.Exec(`PRAGMA user_version = 2`)
	return err
}

// backfillKeyScopes sets scope = keyScope(hash) wherever it differs.
func backfillKeyScopes(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT hash, scope FROM api_keys`)
	if err != nil {
		return err
	}
	stale := []string{}
	for rows.Next() {
		var hash string
		var scope sql.NullString
		if err = rows.Scan(&hash, &scope); err != nil {
			closeRows(rows)
			return err
		}
		if !scope.Valid || scope.String != keyScope(hash) {
			stale = append(stale, hash)
		}
	}
	err = rows.Err()
	closeRows(rows)
	if err != nil {
		return err
	}
	for _, hash := range stale {
		if _, err = tx.Exec(`UPDATE api_keys SET scope = ? WHERE hash = ?`, keyScope(hash), hash); err != nil {
			return err
		}
	}
	return nil
}

// backupLedger writes a consistent VACUUM INTO copy named
// <db>.pre-<tag>-<UTC timestamp>, mode 0600. It never overwrites a file: the
// target is created exclusively (VACUUM INTO accepts an empty file).
func backupLedger(path string, db *sql.DB, tag string) (string, error) {
	name := fmt.Sprintf("%s.pre-%s-%s", path, tag, ledgerNow().UTC().Format("20060102T150405.000000000Z"))
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", fmt.Errorf("create ledger backup: %w", err)
	}
	if err = f.Close(); err != nil {
		return "", err
	}
	if _, err = db.Exec(`VACUUM INTO ?`, name); err != nil {
		return "", fmt.Errorf("back up ledger: %w", err)
	}
	if err = os.Chmod(name, 0600); err != nil {
		return "", err
	}
	f, err = os.Open(name)
	if err != nil {
		return "", err
	}
	errSync := f.Sync()
	if errClose := f.Close(); errSync == nil {
		errSync = errClose
	}
	return name, errSync
}

// ---- Small state: table specs, load, and row diff ----

type rowSet map[string][]any

// stateTable describes one normalized state table. Columns are typed 's'
// (TEXT), 'n' (nullable TEXT, NULL loads as "") or 'i' (INTEGER); the first
// pk columns form the primary key.
type stateTable struct {
	name  string
	cols  []string
	types string
	pk    int
	load  func(l *Ledger, v []any)
	dump  func(l *Ledger, emit func(v ...any))
}

func sv(v any) string { return v.(string) }
func iv(v any) int64  { return v.(int64) }
func bv(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Parent tables precede their children: loads and upserts run in order,
// deletes in reverse.
var stateTables = []stateTable{
	{name: "users", cols: []string{"id", "limit_usd", "spent_usd", "disabled", "overage_blocked"}, types: "sssii", pk: 1,
		load: func(l *Ledger, v []any) {
			u := l.Users[sv(v[0])]
			u.LimitUSD, u.SpentUSD, u.Disabled, u.OverageBlocked = sv(v[1]), sv(v[2]), iv(v[3]) != 0, iv(v[4]) != 0
			l.Users[sv(v[0])] = u
		},
		dump: func(l *Ledger, emit func(...any)) {
			for id, u := range l.Users {
				emit(id, u.LimitUSD, u.SpentUSD, bv(u.Disabled), bv(u.OverageBlocked))
			}
		}},
	{name: "user_providers", cols: []string{"user_id", "position", "provider"}, types: "sis", pk: 2,
		load: func(l *Ledger, v []any) {
			u := l.Users[sv(v[0])]
			u.Providers = append(u.Providers, sv(v[2]))
			l.Users[sv(v[0])] = u
		},
		dump: func(l *Ledger, emit func(...any)) {
			for id, u := range l.Users {
				for i, p := range u.Providers {
					emit(id, int64(i), p)
				}
			}
		}},
	{name: "user_shares", cols: []string{"user_id", "kind", "provider", "percent"}, types: "ssss", pk: 3,
		load: func(l *Ledger, v []any) {
			u := l.Users[sv(v[0])]
			target := &u.PoolShares
			if sv(v[1]) == "credit" {
				target = &u.CreditShares
			}
			if *target == nil {
				*target = map[string]string{}
			}
			(*target)[sv(v[2])] = sv(v[3])
			l.Users[sv(v[0])] = u
		},
		dump: func(l *Ledger, emit func(...any)) {
			for id, u := range l.Users {
				for p, s := range u.PoolShares {
					emit(id, "pool", p, s)
				}
				for p, s := range u.CreditShares {
					emit(id, "credit", p, s)
				}
			}
		}},
	{name: "api_keys", cols: []string{"hash", "user_id", "label", "revoked", "scope"}, types: "sssin", pk: 1,
		load: func(l *Ledger, v []any) {
			l.Keys[sv(v[0])] = Key{User: sv(v[1]), Label: sv(v[2]), Revoked: iv(v[3]) != 0, scope: sv(v[4])}
		},
		dump: func(l *Ledger, emit func(...any)) {
			for h, k := range l.Keys {
				scope := k.scope
				if scope == "" {
					scope = keyScope(h)
				}
				emit(h, k.User, k.Label, bv(k.Revoked), scope)
			}
		}},
	{name: "account_aliases", cols: []string{"name", "provider", "auth_id"}, types: "sss", pk: 1,
		load: func(l *Ledger, v []any) { l.Accounts[sv(v[0])] = AccountAlias{Provider: sv(v[1]), AuthID: sv(v[2])} },
		dump: func(l *Ledger, emit func(...any)) {
			for n, a := range l.Accounts {
				emit(n, a.Provider, a.AuthID)
			}
		}},
	{name: "named_pools", cols: []string{"name", "provider"}, types: "ss", pk: 1,
		load: func(l *Ledger, v []any) {
			p := l.NamedPools[sv(v[0])]
			p.Provider = sv(v[1])
			l.NamedPools[sv(v[0])] = p
		},
		dump: func(l *Ledger, emit func(...any)) {
			for n, p := range l.NamedPools {
				emit(n, p.Provider)
			}
		}},
	{name: "named_pool_selectors", cols: []string{"pool", "position", "selector"}, types: "sis", pk: 2,
		load: func(l *Ledger, v []any) {
			p := l.NamedPools[sv(v[0])]
			p.AccountSelectors = append(p.AccountSelectors, sv(v[2]))
			l.NamedPools[sv(v[0])] = p
		},
		dump: func(l *Ledger, emit func(...any)) {
			for n, p := range l.NamedPools {
				for i, s := range p.AccountSelectors {
					emit(n, int64(i), s)
				}
			}
		}},
	{name: "pool_members", cols: []string{"pool", "auth_id", "member"}, types: "ssi", pk: 2,
		load: func(l *Ledger, v []any) {
			if l.PoolMembers[sv(v[0])] == nil {
				l.PoolMembers[sv(v[0])] = map[string]bool{}
			}
			l.PoolMembers[sv(v[0])][sv(v[1])] = iv(v[2]) != 0
		},
		dump: func(l *Ledger, emit func(...any)) {
			for pool, members := range l.PoolMembers {
				for id, yes := range members {
					emit(pool, id, bv(yes))
				}
			}
		}},
	{name: "pool_windows", cols: []string{"pool", "start", "window_seconds", "consumed"}, types: "siii", pk: 1,
		load: func(l *Ledger, v []any) {
			w := l.Pools[sv(v[0])]
			w.Start, w.WindowSeconds, w.Consumed = iv(v[1]), iv(v[2]), iv(v[3])
			l.Pools[sv(v[0])] = w
		},
		dump: func(l *Ledger, emit func(...any)) {
			for n, w := range l.Pools {
				emit(n, w.Start, w.WindowSeconds, w.Consumed)
			}
		}},
	{name: "pool_window_users", cols: []string{"pool", "user_id", "consumed"}, types: "ssi", pk: 2,
		load: func(l *Ledger, v []any) {
			w := l.Pools[sv(v[0])]
			if w.Users == nil {
				w.Users = map[string]int64{}
			}
			w.Users[sv(v[1])] = iv(v[2])
			l.Pools[sv(v[0])] = w
		},
		dump: func(l *Ledger, emit func(...any)) {
			for n, w := range l.Pools {
				for u, c := range w.Users {
					emit(n, u, c)
				}
			}
		}},
	{name: "reported_pools", cols: []string{"provider"}, types: "s", pk: 1,
		load: func(l *Ledger, v []any) { l.ReportedPools[sv(v[0])] = l.ReportedPools[sv(v[0])] },
		dump: func(l *Ledger, emit func(...any)) {
			for p := range l.ReportedPools {
				emit(p)
			}
		}},
	{name: "reported_accounts", cols: []string{"provider", "auth_id", "observed_at", "pending_user"}, types: "ssss", pk: 2,
		load: func(l *Ledger, v []any) {
			p := l.ReportedPools[sv(v[0])]
			if p.Accounts == nil {
				p.Accounts = map[string]ReportedAccountState{}
			}
			a := p.Accounts[sv(v[1])]
			a.ObservedAt, a.PendingUser = parseLedgerTime(sv(v[2])), sv(v[3])
			p.Accounts[sv(v[1])] = a
			l.ReportedPools[sv(v[0])] = p
		},
		dump: func(l *Ledger, emit func(...any)) {
			for prov, p := range l.ReportedPools {
				for id, a := range p.Accounts {
					emit(prov, id, formatLedgerTime(a.ObservedAt), a.PendingUser)
				}
			}
		}},
	{name: "reported_windows", cols: []string{"provider", "auth_id", "window", "reset_at", "capacity", "remaining", "attempts_tracked"}, types: "sssiiii", pk: 3,
		load: func(l *Ledger, v []any) {
			updateReportedWindow(l, sv(v[0]), sv(v[1]), sv(v[2]), func(w *ReportedWindowState) {
				w.ResetAt, w.Capacity, w.Remaining = iv(v[3]), iv(v[4]), iv(v[5])
				if iv(v[6]) != 0 && w.Attempts == nil {
					w.Attempts = map[string]int64{}
				}
			})
		},
		dump: func(l *Ledger, emit func(...any)) {
			for prov, p := range l.ReportedPools {
				for id, a := range p.Accounts {
					for name, w := range a.Windows {
						emit(prov, id, name, w.ResetAt, w.Capacity, w.Remaining, bv(w.Attempts != nil))
					}
				}
			}
		}},
	{name: "reported_window_users", cols: []string{"provider", "auth_id", "window", "user_id", "consumed"}, types: "ssssi", pk: 4,
		load: func(l *Ledger, v []any) {
			updateReportedWindow(l, sv(v[0]), sv(v[1]), sv(v[2]), func(w *ReportedWindowState) {
				if w.Users == nil {
					w.Users = map[string]int64{}
				}
				w.Users[sv(v[3])] = iv(v[4])
			})
		},
		dump: func(l *Ledger, emit func(...any)) {
			for prov, p := range l.ReportedPools {
				for id, a := range p.Accounts {
					for name, w := range a.Windows {
						for u, c := range w.Users {
							emit(prov, id, name, u, c)
						}
					}
				}
			}
		}},
	{name: "reported_window_attempts", cols: []string{"provider", "auth_id", "window", "user_id", "attempts"}, types: "ssssi", pk: 4,
		load: func(l *Ledger, v []any) {
			updateReportedWindow(l, sv(v[0]), sv(v[1]), sv(v[2]), func(w *ReportedWindowState) {
				if w.Attempts == nil {
					w.Attempts = map[string]int64{}
				}
				w.Attempts[sv(v[3])] = iv(v[4])
			})
		},
		dump: func(l *Ledger, emit func(...any)) {
			for prov, p := range l.ReportedPools {
				for id, a := range p.Accounts {
					for name, w := range a.Windows {
						for u, c := range w.Attempts {
							emit(prov, id, name, u, c)
						}
					}
				}
			}
		}},
	{name: "reported_seeds", cols: []string{"provider", "auth_id", "observed_at"}, types: "sss", pk: 2,
		load: func(l *Ledger, v []any) {
			p := l.ReportedPools[sv(v[0])]
			if p.Seeds == nil {
				p.Seeds = map[string]ReportedQuotaSeed{}
			}
			s := p.Seeds[sv(v[1])]
			s.ObservedAt = parseLedgerTime(sv(v[2]))
			p.Seeds[sv(v[1])] = s
			l.ReportedPools[sv(v[0])] = p
		},
		dump: func(l *Ledger, emit func(...any)) {
			for prov, p := range l.ReportedPools {
				for id, s := range p.Seeds {
					emit(prov, id, formatLedgerTime(s.ObservedAt))
				}
			}
		}},
	{name: "reported_seed_signals", cols: []string{"provider", "auth_id", "name", "value"}, types: "ssss", pk: 3,
		load: func(l *Ledger, v []any) {
			p := l.ReportedPools[sv(v[0])]
			if p.Seeds == nil {
				p.Seeds = map[string]ReportedQuotaSeed{}
			}
			s := p.Seeds[sv(v[1])]
			if s.Signals == nil {
				s.Signals = map[string]string{}
			}
			s.Signals[sv(v[2])] = sv(v[3])
			p.Seeds[sv(v[1])] = s
			l.ReportedPools[sv(v[0])] = p
		},
		dump: func(l *Ledger, emit func(...any)) {
			for prov, p := range l.ReportedPools {
				for id, s := range p.Seeds {
					for k, val := range s.Signals {
						emit(prov, id, k, val)
					}
				}
			}
		}},
	{name: "credit_pools", cols: []string{"provider"}, types: "s", pk: 1,
		load: func(l *Ledger, v []any) { l.CreditPools[sv(v[0])] = l.CreditPools[sv(v[0])] },
		dump: func(l *Ledger, emit func(...any)) {
			for p := range l.CreditPools {
				emit(p)
			}
		}},
	{name: "credit_accounts", cols: []string{"provider", "auth_id", "observed_at", "capacity", "remaining", "pending_user", "attempts_tracked"}, types: "ssssssi", pk: 2,
		load: func(l *Ledger, v []any) {
			updateCreditAccount(l, sv(v[0]), sv(v[1]), func(a *CreditAccountState) {
				a.ObservedAt, a.Capacity, a.Remaining, a.PendingUser = parseLedgerTime(sv(v[2])), sv(v[3]), sv(v[4]), sv(v[5])
				if iv(v[6]) != 0 && a.Attempts == nil {
					a.Attempts = map[string]int64{}
				}
			})
		},
		dump: func(l *Ledger, emit func(...any)) {
			for prov, p := range l.CreditPools {
				for id, a := range p.Accounts {
					emit(prov, id, formatLedgerTime(a.ObservedAt), a.Capacity, a.Remaining, a.PendingUser, bv(a.Attempts != nil))
				}
			}
		}},
	{name: "credit_account_users", cols: []string{"provider", "auth_id", "user_id", "used"}, types: "ssss", pk: 3,
		load: func(l *Ledger, v []any) {
			updateCreditAccount(l, sv(v[0]), sv(v[1]), func(a *CreditAccountState) {
				if a.Users == nil {
					a.Users = map[string]string{}
				}
				a.Users[sv(v[2])] = sv(v[3])
			})
		},
		dump: func(l *Ledger, emit func(...any)) {
			for prov, p := range l.CreditPools {
				for id, a := range p.Accounts {
					for u, used := range a.Users {
						emit(prov, id, u, used)
					}
				}
			}
		}},
	{name: "credit_account_attempts", cols: []string{"provider", "auth_id", "user_id", "attempts"}, types: "sssi", pk: 3,
		load: func(l *Ledger, v []any) {
			updateCreditAccount(l, sv(v[0]), sv(v[1]), func(a *CreditAccountState) {
				if a.Attempts == nil {
					a.Attempts = map[string]int64{}
				}
				a.Attempts[sv(v[2])] = iv(v[3])
			})
		},
		dump: func(l *Ledger, emit func(...any)) {
			for prov, p := range l.CreditPools {
				for id, a := range p.Accounts {
					for u, c := range a.Attempts {
						emit(prov, id, u, c)
					}
				}
			}
		}},
}

func updateReportedWindow(l *Ledger, provider, authID, window string, edit func(*ReportedWindowState)) {
	p := l.ReportedPools[provider]
	if p.Accounts == nil {
		p.Accounts = map[string]ReportedAccountState{}
	}
	a := p.Accounts[authID]
	if a.Windows == nil {
		a.Windows = map[string]ReportedWindowState{}
	}
	w := a.Windows[window]
	edit(&w)
	a.Windows[window] = w
	p.Accounts[authID] = a
	l.ReportedPools[provider] = p
}

func updateCreditAccount(l *Ledger, provider, authID string, edit func(*CreditAccountState)) {
	p := l.CreditPools[provider]
	if p.Accounts == nil {
		p.Accounts = map[string]CreditAccountState{}
	}
	a := p.Accounts[authID]
	edit(&a)
	p.Accounts[authID] = a
	l.CreditPools[provider] = p
}

func loadLedgerState(q interface {
	Query(string, ...any) (*sql.Rows, error)
}) (*Ledger, error) {
	l := emptyLedger()
	for _, t := range stateTables {
		order := strings.Join(t.cols[:t.pk], ", ")
		rows, err := q.Query(`SELECT ` + strings.Join(t.cols, ", ") + ` FROM ` + t.name + ` ORDER BY ` + order)
		if err != nil {
			return nil, fmt.Errorf("read ledger %s: %w", t.name, err)
		}
		values := make([]any, len(t.cols))
		ptrs := make([]any, len(t.cols))
		for rows.Next() {
			for i := range t.types {
				switch t.types[i] {
				case 'i':
					ptrs[i] = new(int64)
				case 'n':
					ptrs[i] = new(sql.NullString)
				default:
					ptrs[i] = new(string)
				}
			}
			if err = rows.Scan(ptrs...); err != nil {
				closeRows(rows)
				return nil, fmt.Errorf("read ledger %s: %w", t.name, err)
			}
			for i, p := range ptrs {
				switch v := p.(type) {
				case *int64:
					values[i] = *v
				case *string:
					values[i] = *v
				case *sql.NullString:
					values[i] = v.String
				}
			}
			t.load(l, values)
		}
		err = rows.Err()
		closeRows(rows)
		if err != nil {
			return nil, fmt.Errorf("read ledger %s: %w", t.name, err)
		}
	}
	return l, nil
}

func rowKey(v []any, pk int) string {
	var b strings.Builder
	for _, x := range v[:pk] {
		fmt.Fprintf(&b, "%v\x00", x)
	}
	return b.String()
}

// ledgerRows flattens small state into rows per table.
func ledgerRows(l *Ledger) map[string]rowSet {
	out := make(map[string]rowSet, len(stateTables))
	for _, t := range stateTables {
		rows := rowSet{}
		t.dump(l, func(v ...any) { rows[rowKey(v, t.pk)] = v })
		out[t.name] = rows
	}
	return out
}

func sameRow(a, b []any) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// persistState writes only the rows that differ between before and after.
func persistState(tx *ledgerTx, before, after map[string]rowSet) error {
	for i := len(stateTables) - 1; i >= 0; i-- {
		t := stateTables[i]
		where := make([]string, t.pk)
		for j, c := range t.cols[:t.pk] {
			where[j] = c + " = ?"
		}
		query := `DELETE FROM ` + t.name + ` WHERE ` + strings.Join(where, " AND ")
		for _, k := range sortedKeys(before[t.name]) {
			if _, ok := after[t.name][k]; ok {
				continue
			}
			if _, err := tx.Exec(query, before[t.name][k][:t.pk]...); err != nil {
				return fmt.Errorf("write ledger %s: %w", t.name, err)
			}
		}
	}
	for _, t := range stateTables {
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(t.cols)), ", ")
		query := `INSERT INTO ` + t.name + ` (` + strings.Join(t.cols, ", ") + `) VALUES (` + marks + `) ON CONFLICT (` + strings.Join(t.cols[:t.pk], ", ") + `) DO `
		if len(t.cols) == t.pk {
			query += `NOTHING`
		} else {
			sets := make([]string, 0, len(t.cols)-t.pk)
			for _, c := range t.cols[t.pk:] {
				sets = append(sets, c+" = excluded."+c)
			}
			query += `UPDATE SET ` + strings.Join(sets, ", ")
		}
		for _, k := range sortedKeys(after[t.name]) {
			v := after[t.name][k]
			if old, ok := before[t.name][k]; ok && sameRow(old, v) {
				continue
			}
			if _, err := tx.Exec(query, v...); err != nil {
				return fmt.Errorf("write ledger %s: %w", t.name, err)
			}
		}
	}
	return nil
}

// ---- History: attempts and usage records ----

type usageKey struct{ attempt, record string }

// ledgerStage holds history writes until commit.
type ledgerStage struct {
	attempts map[string]Debit
	usage    map[usageKey]UsageMetric
	// audit holds reset audit rows only for ledgers without a transaction
	// (unit tests, creation and migration); see appendResetAudit.
	audit []QuotaResetAudit
}

func (s ledgerStage) clone() ledgerStage {
	var out ledgerStage
	if s.attempts != nil {
		out.attempts = make(map[string]Debit, len(s.attempts))
		for id, d := range s.attempts {
			d.Events = cloneEvents(d.Events)
			out.attempts[id] = d
		}
	}
	out.audit = append([]QuotaResetAudit(nil), s.audit...)
	if s.usage != nil {
		out.usage = make(map[usageKey]UsageMetric, len(s.usage))
		for k, m := range s.usage {
			out.usage[k] = m
		}
	}
	return out
}

const attemptCols = `user_id, key_hash, provider, model, identity_only, amount_usd, input_usd, output_usd, actual_usd, settled, rate_input, rate_output, rate_cache_read, rate_cache_write, rate_source, rate_unsupported`

func scanAttempt(row interface{ Scan(...any) error }, d *Debit) error {
	var identity, settled, unsupported int64
	err := row.Scan(&d.User, &d.KeyHash, &d.Provider, &d.Model, &identity, &d.AmountUSD, &d.InputUSD, &d.OutputUSD, &d.ActualUSD, &settled, &d.EstimateRates.Input, &d.EstimateRates.Output, &d.EstimateRates.CacheRead, &d.EstimateRates.CacheWrite, &d.EstimateRates.Source, &unsupported)
	d.IdentityOnly, d.Settled, d.EstimateRates.Unsupported = identity != 0, settled != 0, unsupported != 0
	return err
}

// storedAttempt reads a committed attempt row, ignoring staged writes.
func (l *Ledger) storedAttempt(id string) (Debit, bool, error) {
	if l.store == nil {
		return Debit{}, false, nil
	}
	var d Debit
	err := scanAttempt(l.store.QueryRow(`SELECT `+attemptCols+` FROM attempts WHERE attempt_id = ?`, id), &d)
	if errors.Is(err, sql.ErrNoRows) {
		return Debit{}, false, nil
	}
	if err != nil {
		return Debit{}, false, fmt.Errorf("read attempt: %w", err)
	}
	rows, err := l.store.Query(`SELECT request_id FROM attempt_events WHERE attempt_id = ?`, id)
	if err != nil {
		return Debit{}, false, fmt.Errorf("read attempt events: %w", err)
	}
	defer closeRows(rows)
	for rows.Next() {
		var event string
		if err = rows.Scan(&event); err != nil {
			return Debit{}, false, err
		}
		if d.Events == nil {
			d.Events = map[string]bool{}
		}
		d.Events[event] = true
	}
	return d, true, rows.Err()
}

// attempt returns the staged or stored debit for one execution attempt.
func (l *Ledger) attempt(id string) (Debit, bool, error) {
	if d, ok := l.stage.attempts[id]; ok {
		d.Events = cloneEvents(d.Events)
		return d, true, nil
	}
	return l.storedAttempt(id)
}

func (l *Ledger) hasAttempt(id string) (bool, error) {
	if _, ok := l.stage.attempts[id]; ok {
		return true, nil
	}
	if l.store == nil {
		return false, nil
	}
	var one int
	err := l.store.QueryRow(`SELECT 1 FROM attempts WHERE attempt_id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read attempt: %w", err)
	}
	return true, nil
}

// putAttempt stages an attempt insert or update for commit.
func (l *Ledger) putAttempt(id string, d Debit) {
	if l.stage.attempts == nil {
		l.stage.attempts = map[string]Debit{}
	}
	d.Events = cloneEvents(d.Events)
	l.stage.attempts[id] = d
}

func (l *Ledger) hasUsage(attemptID, recordID string) (bool, error) {
	if _, ok := l.stage.usage[usageKey{attemptID, recordID}]; ok {
		return true, nil
	}
	if l.store == nil {
		return false, nil
	}
	var one int
	err := l.store.QueryRow(`SELECT 1 FROM usage_records WHERE attempt_id = ? AND record_id = ?`, attemptID, recordID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read usage record: %w", err)
	}
	return true, nil
}

// putUsage stages an immutable usage record for commit.
func (l *Ledger) putUsage(m UsageMetric) {
	if l.stage.usage == nil {
		l.stage.usage = map[usageKey]UsageMetric{}
	}
	l.stage.usage[usageKey{m.AttemptID, m.RecordID}] = m
}

func nullInt(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}
func nullText(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// flushStage writes staged history and maintains rollups in the same transaction.
func flushStage(tx *ledgerTx, l *Ledger) error {
	sink := &sqlRollupSink{tx: tx}
	for _, id := range sortedKeys(l.stage.attempts) {
		d := l.stage.attempts[id]
		old, found, err := l.storedAttempt(id)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO attempts (attempt_id, `+attemptCols+`, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (attempt_id) DO UPDATE SET user_id = excluded.user_id, key_hash = excluded.key_hash, provider = excluded.provider, model = excluded.model, identity_only = excluded.identity_only, amount_usd = excluded.amount_usd, input_usd = excluded.input_usd, output_usd = excluded.output_usd, actual_usd = excluded.actual_usd, settled = excluded.settled, rate_input = excluded.rate_input, rate_output = excluded.rate_output, rate_cache_read = excluded.rate_cache_read, rate_cache_write = excluded.rate_cache_write, rate_source = excluded.rate_source, rate_unsupported = excluded.rate_unsupported`,
			id, d.User, d.KeyHash, d.Provider, d.Model, bv(d.IdentityOnly), d.AmountUSD, d.InputUSD, d.OutputUSD, d.ActualUSD, bv(d.Settled), d.EstimateRates.Input, d.EstimateRates.Output, d.EstimateRates.CacheRead, d.EstimateRates.CacheWrite, d.EstimateRates.Source, bv(d.EstimateRates.Unsupported), formatLedgerTime(ledgerNow())); err != nil {
			return fmt.Errorf("write attempt: %w", err)
		}
		for _, event := range sortedKeys(d.Events) {
			if !d.Events[event] || old.Events[event] {
				continue
			}
			if _, err = tx.Exec(`INSERT INTO attempt_events (attempt_id, request_id) VALUES (?, ?) ON CONFLICT DO NOTHING`, id, event); err != nil {
				return fmt.Errorf("write attempt event: %w", err)
			}
		}
		var prior *Debit
		if found {
			prior = &old
		}
		if err = applyRollups(sink, attemptRollups(prior, d)); err != nil {
			return err
		}
	}
	keys := make([]usageKey, 0, len(l.stage.usage))
	for k := range l.stage.usage {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].attempt == keys[j].attempt {
			return keys[i].record < keys[j].record
		}
		return keys[i].attempt < keys[j].attempt
	})
	for _, k := range keys {
		inserted, err := insertUsage(tx, l.stage.usage[k])
		if err != nil {
			return err
		}
		if inserted {
			if err = applyRollups(sink, usageRollups(l.stage.usage[k])); err != nil {
				return err
			}
		}
	}
	for _, a := range l.stage.audit {
		if err := insertResetAudit(tx, a); err != nil {
			return err
		}
	}
	return sink.flush()
}

func insertResetAudit(tx *ledgerTx, a QuotaResetAudit) error {
	if _, err := tx.Exec(`INSERT INTO quota_reset_audit (at, resource, pool, provider, auth_id, reason) VALUES (?, ?, ?, ?, ?, ?)`,
		formatLedgerTime(a.Timestamp), a.Resource, a.Pool, a.Provider, a.AuthID, a.Reason); err != nil {
		return fmt.Errorf("write quota reset audit: %w", err)
	}
	return nil
}

// appendResetAudit inserts directly in the open transaction; ledgers without
// one (unit tests, creation) stage the row instead.
func appendResetAudit(l *Ledger, a QuotaResetAudit) error {
	if l.store != nil {
		return insertResetAudit(l.store, a)
	}
	l.stage.audit = append(l.stage.audit, a)
	return nil
}

// resetAudit returns committed reset audit rows in insertion order, followed
// by any staged rows.
func (l *Ledger) resetAudit() ([]QuotaResetAudit, error) {
	out := []QuotaResetAudit{}
	if l.store != nil {
		rows, err := l.store.Query(`SELECT at, resource, pool, provider, auth_id, reason FROM quota_reset_audit ORDER BY id`)
		if err != nil {
			return nil, fmt.Errorf("read quota reset audit: %w", err)
		}
		defer closeRows(rows)
		for rows.Next() {
			var a QuotaResetAudit
			var at string
			if err = rows.Scan(&at, &a.Resource, &a.Pool, &a.Provider, &a.AuthID, &a.Reason); err != nil {
				return nil, err
			}
			a.Timestamp = parseLedgerTime(at)
			out = append(out, a)
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
	}
	return append(out, l.stage.audit...), nil
}

func insertUsage(tx *ledgerTx, m UsageMetric) (bool, error) {
	reported, err := json.Marshal(m.Reported)
	if err != nil {
		return false, err
	}
	res, err := tx.Exec(`INSERT INTO usage_records (attempt_id, record_id, user_id, key_hash, provider, model, requested_at, failed, quality, input_tokens, output_tokens, cache_hit_tokens, cache_miss_tokens, cache_creation_tokens, reasoning_tokens, unclassified_tokens, estimated_usd, billed_usd, price_source, reported_usage)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (attempt_id, record_id) DO NOTHING`,
		m.AttemptID, m.RecordID, m.User, m.KeyHash, m.Provider, m.Model, formatLedgerTime(m.RequestedAt), bv(m.Failed), m.Quality,
		nullInt(m.Input), nullInt(m.Output), nullInt(m.CacheHit), nullInt(m.CacheMiss), nullInt(m.CacheCreation), nullInt(m.Reasoning), nullInt(m.Unclassified),
		nullText(m.EstimatedUSD), nullText(m.BilledUSD), m.PriceSource, string(reported))
	if err != nil {
		return false, fmt.Errorf("write usage record: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

const usageCols = `attempt_id, record_id, user_id, key_hash, provider, model, requested_at, failed, quality, input_tokens, output_tokens, cache_hit_tokens, cache_miss_tokens, cache_creation_tokens, reasoning_tokens, unclassified_tokens, estimated_usd, billed_usd, price_source, reported_usage`

func scanUsage(rows *sql.Rows) (UsageMetric, error) {
	var m UsageMetric
	var requested, reported string
	var failed int64
	var in, out, hit, miss, creation, reasoning, unclassified sql.NullInt64
	var estimated, billed sql.NullString
	if err := rows.Scan(&m.AttemptID, &m.RecordID, &m.User, &m.KeyHash, &m.Provider, &m.Model, &requested, &failed, &m.Quality, &in, &out, &hit, &miss, &creation, &reasoning, &unclassified, &estimated, &billed, &m.PriceSource, &reported); err != nil {
		return m, err
	}
	m.RequestedAt, m.Failed = parseLedgerTime(requested), failed != 0
	for _, pair := range []struct {
		dst **int64
		src sql.NullInt64
	}{{&m.Input, in}, {&m.Output, out}, {&m.CacheHit, hit}, {&m.CacheMiss, miss}, {&m.CacheCreation, creation}, {&m.Reasoning, reasoning}, {&m.Unclassified, unclassified}} {
		if pair.src.Valid {
			*pair.dst = tokenValue(pair.src.Int64)
		}
	}
	if estimated.Valid {
		m.EstimatedUSD = &estimated.String
	}
	if billed.Valid {
		m.BilledUSD = &billed.String
	}
	if err := json.Unmarshal([]byte(reported), &m.Reported); err != nil {
		return m, fmt.Errorf("decode reported usage: %w", err)
	}
	return m, nil
}

func usageLess(a, b UsageMetric) bool {
	if a.RequestedAt.Equal(b.RequestedAt) {
		if a.AttemptID == b.AttemptID {
			return a.RecordID < b.RecordID
		}
		return a.AttemptID < b.AttemptID
	}
	return a.RequestedAt.Before(b.RequestedAt)
}

// eachUsage streams committed and staged usage records ordered by
// requested_at, attempt_id, record_id.
func (l *Ledger) eachUsage(fn func(UsageMetric) error) error {
	staged := make([]UsageMetric, 0, len(l.stage.usage))
	for _, m := range l.stage.usage {
		staged = append(staged, m)
	}
	sort.Slice(staged, func(i, j int) bool { return usageLess(staged[i], staged[j]) })
	if l.store != nil {
		rows, err := l.store.Query(`SELECT ` + usageCols + ` FROM usage_records ORDER BY requested_at, attempt_id, record_id`)
		if err != nil {
			return fmt.Errorf("read usage records: %w", err)
		}
		defer closeRows(rows)
		for rows.Next() {
			m, err := scanUsage(rows)
			if err != nil {
				return err
			}
			if _, dup := l.stage.usage[usageKey{m.AttemptID, m.RecordID}]; dup {
				continue
			}
			for len(staged) > 0 && usageLess(staged[0], m) {
				if err = fn(staged[0]); err != nil {
					return err
				}
				staged = staged[1:]
			}
			if err = fn(m); err != nil {
				return err
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
	}
	for _, m := range staged {
		if err := fn(m); err != nil {
			return err
		}
	}
	return nil
}

func closeRows(rows *sql.Rows) {
	if errClose := rows.Close(); errClose != nil {
		logrus.Errorf("close ledger rows: %v", errClose)
	}
}

// ---- Creation and migration ----

// checkNewLedgerPath refuses a target that already exists or that has leftover
// SQLite sidecars: SQLite would replay a stale -wal into the new database.
func checkNewLedgerPath(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("ledger already exists: %s", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, name := range []string{path + "-wal", path + "-shm", path + "-journal"} {
		if _, err := os.Lstat(name); err == nil {
			return fmt.Errorf("refusing to create ledger: leftover SQLite sidecar %s exists (it belongs to a previous database at this path; move or delete it after confirming it is not needed)", name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// createLedger builds a complete database in a fresh private temporary
// directory (so no stale sidecar can exist next to it) and links it into
// place, so it never replaces an existing file and a partial ledger is never
// visible. Staged history on l becomes rows with rollups.
func createLedger(path string, l *Ledger) (err error) {
	if err = checkLedgerDir(path); err != nil {
		return err
	}
	if err = checkNewLedgerPath(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmpDir, err := os.MkdirTemp(dir, ".tenant-ledger-init-*")
	if err != nil {
		return err
	}
	defer func() {
		// tmpDir is the directory MkdirTemp just created under dir.
		if filepath.Dir(tmpDir) != dir || !strings.HasPrefix(filepath.Base(tmpDir), ".tenant-ledger-init-") {
			logrus.Errorf("refusing to remove unexpected temporary path %s", tmpDir)
			return
		}
		if errRemove := os.RemoveAll(tmpDir); errRemove != nil {
			logrus.Errorf("remove temporary ledger: %v", errRemove)
		}
	}()
	tmp := filepath.Join(tmpDir, "ledger.db")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err = f.Chmod(0600); err == nil {
		err = f.Close()
	} else if errClose := f.Close(); errClose != nil {
		logrus.Errorf("close temporary ledger: %v", errClose)
	}
	if err != nil {
		return err
	}
	if err = buildLedger(tmp, l); err != nil {
		return err
	}
	// Recheck right before publishing in case a sidecar appeared meanwhile.
	if err = checkNewLedgerPath(path); err != nil {
		return err
	}
	if err = os.Link(tmp, path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() {
		if errClose := d.Close(); errClose != nil {
			logrus.Errorf("close ledger directory: %v", errClose)
		}
	}()
	return d.Sync()
}

func buildLedger(path string, l *Ledger) (err error) {
	db, err := sql.Open("sqlite", ledgerDSN(path, true))
	if err != nil {
		return err
	}
	// Closing the only connection checkpoints the WAL into the database file.
	defer func() {
		if errClose := db.Close(); errClose != nil && err == nil {
			err = errClose
		}
	}()
	db.SetMaxOpenConns(1)
	sqlTx, err := db.Begin()
	if err != nil {
		return err
	}
	tx := &ledgerTx{tx: sqlTx}
	defer func() {
		if err != nil {
			if errRollback := sqlTx.Rollback(); errRollback != nil && !errors.Is(errRollback, sql.ErrTxDone) {
				logrus.Errorf("roll back ledger creation: %v", errRollback)
			}
		}
	}()
	if _, err = tx.Exec(ledgerSchema); err != nil {
		return fmt.Errorf("create ledger schema: %w", err)
	}
	if err = persistState(tx, ledgerRows(emptyLedger()), ledgerRows(l)); err != nil {
		return err
	}
	l.store = tx
	defer func() { l.store = nil }()
	if err = flushStage(tx, l); err != nil {
		return err
	}
	// Imported legacy attempts have no known creation time.
	if _, err = tx.Exec(`UPDATE attempts SET created_at = NULL`); err != nil {
		return err
	}
	// The version is written last, so a partially built file is never accepted.
	if _, err = tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, ledgerSchemaVersion)); err != nil {
		return err
	}
	return sqlTx.Commit()
}

// legacyLedger is the former whole-file JSON format, including history.
type legacyLedger struct {
	Ledger
	ResetAudit []QuotaResetAudit      `json:"reset_audit,omitempty"`
	Debits     map[string]Debit       `json:"debits"`
	Metrics    map[string]UsageMetric `json:"metrics"`
}

type migrationCounts struct {
	Users, Keys, Attempts, UsageRecords int
}

// migrateJSON merges legacy JSON ledgers into a new SQLite ledger. Policy state
// comes from the last (newest) source; debits and metrics are the union, later
// sources winning on id collisions.
func migrateJSON(target string, sources []string) (migrationCounts, error) {
	if len(sources) == 0 {
		return migrationCounts{}, errors.New("usage: migrate-json LEGACY_JSON...")
	}
	if err := checkNewLedgerPath(target); err != nil {
		return migrationCounts{}, err
	}
	out := emptyLedger()
	for _, src := range sources {
		b, err := os.ReadFile(src)
		if err != nil {
			return migrationCounts{}, err
		}
		var legacy legacyLedger
		if err = json.Unmarshal(b, &legacy); err != nil {
			return migrationCounts{}, fmt.Errorf("decode %s: %w", src, err)
		}
		for id, d := range legacy.Debits {
			out.putAttempt(id, d)
		}
		for key, m := range legacy.Metrics {
			if m.AttemptID == "" || m.RecordID == "" {
				var ids []string
				if json.Unmarshal([]byte(key), &ids) != nil || len(ids) != 2 {
					return migrationCounts{}, fmt.Errorf("%s: metric %q lacks attempt and record ids", src, key)
				}
				m.AttemptID, m.RecordID = ids[0], ids[1]
			}
			out.putUsage(m)
		}
		state := cloneLedger(&legacy.Ledger)
		normalizeLedger(state)
		// The reset audit is append-only history, like debits; keep the newest
		// source's list, which already contains its predecessors' entries.
		out.stage.audit = append([]QuotaResetAudit(nil), legacy.ResetAudit...)
		state.stage = out.stage
		out = state
	}
	counts := migrationCounts{Users: len(out.Users), Keys: len(out.Keys), Attempts: len(out.stage.attempts), UsageRecords: len(out.stage.usage)}
	return counts, createLedger(target, out)
}

func normalizeLedger(l *Ledger) {
	e := emptyLedger()
	if l.NamedPools == nil {
		l.NamedPools = e.NamedPools
	}
	if l.PoolMembers == nil {
		l.PoolMembers = e.PoolMembers
	}
	if l.Accounts == nil {
		l.Accounts = e.Accounts
	}
	if l.CreditPools == nil {
		l.CreditPools = e.CreditPools
	}
	if l.Users == nil {
		l.Users = e.Users
	}
	if l.Keys == nil {
		l.Keys = e.Keys
	}
	if l.Pools == nil {
		l.Pools = e.Pools
	}
	if l.ReportedPools == nil {
		l.ReportedPools = e.ReportedPools
	}
}
