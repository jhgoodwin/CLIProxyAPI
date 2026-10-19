//go:build linux && cgo

package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"
)

const policyRefreshInterval = 5 * time.Second

var policyNow = time.Now

// cloneWorking copies mutable accounting only. Policy maps are immutable on the
// server path; administration loads a separate ledger in its own transaction.
func cloneWorking(l *Ledger) *Ledger {
	shallow := *l
	shallow.Keys = nil
	shallow.Accounts = nil
	shallow.NamedPools = nil
	out := cloneLedger(&shallow)
	out.Keys, out.Accounts, out.NamedPools = l.Keys, l.Accounts, l.NamedPools
	out.scopes = l.scopes
	return out
}

// withWorking is the server path. No SQL on a warm read. Mutation checks the
// pinned writer's data_version inside BEGIN IMMEDIATE, so no CLI commit can
// intervene between validation/reload and explicit writes.
func withWorking(path string, mutate bool, fn func(*Ledger) error) error {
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
	now := policyNow()
	if !mutate && h.working != nil && now.Sub(h.checked) < policyRefreshInterval {
		return fn(h.working)
	}
	if h.conn == nil {
		h.conn, err = h.write.Conn(context.Background())
		if err != nil {
			return err
		}
		h.working = nil
	}
	sqlTx, err := h.conn.BeginTx(context.Background(), nil)
	if err != nil {
		_ = h.conn.Close()
		h.conn = nil
		h.working = nil
		return fmt.Errorf("begin working ledger: %w", err)
	}
	sqlStats.txs.Add(1)
	defer func() { _ = sqlTx.Rollback() }()
	tx := &ledgerTx{tx: sqlTx}
	var version int64
	if err = tx.QueryRow(`PRAGMA data_version`).Scan(&version); err != nil {
		return err
	}
	base := h.working
	if base == nil || version != h.version {
		base, err = loadLedgerState(tx)
		if err != nil {
			return err
		}
		base.scopes = make(map[string]string, len(base.Keys))
		for hash, k := range base.Keys {
			scope := k.scope
			if scope == "" {
				scope = keyScope(hash)
			}
			base.scopes[scope] = hash
		}
	}
	if !mutate {
		// Publish only a complete load and its version from this locked snapshot.
		if err = sqlTx.Commit(); err != nil {
			return err
		}
		h.working, h.version, h.checked = base, version, now
		return fn(base)
	}
	next := cloneWorking(base)
	next.store = tx
	if err = fn(next); err != nil {
		return err
	}
	if err = persistWorking(tx, base, next); err != nil {
		return err
	}
	if err = flushStage(tx, next); err != nil {
		return err
	}
	if beforeLedgerCommit != nil {
		if err = beforeLedgerCommit(); err != nil {
			return err
		}
	}
	if err = sqlTx.Commit(); err != nil {
		return fmt.Errorf("commit working ledger: %w", err)
	}
	next.store = nil
	next.stage = ledgerStage{}
	h.working, h.version, h.checked = next, version, now
	return nil
}

// persistWorking writes only typed accounting fields. No policy saveback and no
// generic row flatten/diff. Small quota collections are compared in memory;
// changed account children are replaced under their keyed parent transaction.
func persistWorking(tx *ledgerTx, before, after *Ledger) error {
	exec := func(q string, args ...any) error { _, err := tx.Exec(q, args...); return err }
	for id, u := range after.Users {
		old, ok := before.Users[id]
		if !ok {
			return errors.New("working user missing")
		}
		if u.SpentUSD != old.SpentUSD || u.OverageBlocked != old.OverageBlocked {
			if err := exec(`UPDATE users SET spent_usd=?, overage_blocked=? WHERE id=?`, u.SpentUSD, bv(u.OverageBlocked), id); err != nil {
				return err
			}
		}
	}
	for pool, members := range after.PoolMembers {
		for id, yes := range members {
			if before.PoolMembers[pool][id] != yes {
				if err := exec(`INSERT INTO pool_members(pool,auth_id,member) VALUES(?,?,?) ON CONFLICT(pool,auth_id) DO UPDATE SET member=excluded.member`, pool, id, bv(yes)); err != nil {
					return err
				}
			}
		}
	}
	for name, w := range after.Pools {
		if !reflect.DeepEqual(before.Pools[name], w) {
			if err := exec(`INSERT INTO pool_windows(pool,start,window_seconds,consumed) VALUES(?,?,?,?) ON CONFLICT(pool) DO UPDATE SET start=excluded.start,window_seconds=excluded.window_seconds,consumed=excluded.consumed`, name, w.Start, w.WindowSeconds, w.Consumed); err != nil {
				return err
			}
			if err := exec(`DELETE FROM pool_window_users WHERE pool=?`, name); err != nil {
				return err
			}
			for user, n := range w.Users {
				if err := exec(`INSERT INTO pool_window_users(pool,user_id,consumed) VALUES(?,?,?)`, name, user, n); err != nil {
					return err
				}
			}
		}
	}
	for provider, p := range after.ReportedPools {
		for id, a := range p.Accounts {
			if reflect.DeepEqual(before.ReportedPools[provider].Accounts[id], a) {
				continue
			}
			if err := exec(`INSERT OR IGNORE INTO reported_pools(provider) VALUES(?)`, provider); err != nil {
				return err
			}
			if err := exec(`INSERT INTO reported_accounts(provider,auth_id,observed_at,pending_user) VALUES(?,?,?,?) ON CONFLICT(provider,auth_id) DO UPDATE SET observed_at=excluded.observed_at,pending_user=excluded.pending_user`, provider, id, formatLedgerTime(a.ObservedAt), a.PendingUser); err != nil {
				return err
			}
			if err := exec(`DELETE FROM reported_window_attempts WHERE provider=? AND auth_id=?`, provider, id); err != nil {
				return err
			}
			if err := exec(`DELETE FROM reported_window_users WHERE provider=? AND auth_id=?`, provider, id); err != nil {
				return err
			}
			if err := exec(`DELETE FROM reported_windows WHERE provider=? AND auth_id=?`, provider, id); err != nil {
				return err
			}
			for name, w := range a.Windows {
				if err := exec(`INSERT INTO reported_windows(provider,auth_id,window,reset_at,capacity,remaining,attempts_tracked) VALUES(?,?,?,?,?,?,?)`, provider, id, name, w.ResetAt, w.Capacity, w.Remaining, bv(w.Attempts != nil)); err != nil {
					return err
				}
				for user, n := range w.Users {
					if err := exec(`INSERT INTO reported_window_users(provider,auth_id,window,user_id,consumed) VALUES(?,?,?,?,?)`, provider, id, name, user, n); err != nil {
						return err
					}
				}
				for user, n := range w.Attempts {
					if err := exec(`INSERT INTO reported_window_attempts(provider,auth_id,window,user_id,attempts) VALUES(?,?,?,?,?)`, provider, id, name, user, n); err != nil {
						return err
					}
				}
			}
		}
	}
	for provider, p := range after.CreditPools {
		for id, a := range p.Accounts {
			if reflect.DeepEqual(before.CreditPools[provider].Accounts[id], a) {
				continue
			}
			if err := exec(`INSERT OR IGNORE INTO credit_pools(provider) VALUES(?)`, provider); err != nil {
				return err
			}
			if err := exec(`INSERT INTO credit_accounts(provider,auth_id,observed_at,capacity,remaining,pending_user,attempts_tracked) VALUES(?,?,?,?,?,?,?) ON CONFLICT(provider,auth_id) DO UPDATE SET observed_at=excluded.observed_at,capacity=excluded.capacity,remaining=excluded.remaining,pending_user=excluded.pending_user,attempts_tracked=excluded.attempts_tracked`, provider, id, formatLedgerTime(a.ObservedAt), a.Capacity, a.Remaining, a.PendingUser, bv(a.Attempts != nil)); err != nil {
				return err
			}
			if err := exec(`DELETE FROM credit_account_attempts WHERE provider=? AND auth_id=?`, provider, id); err != nil {
				return err
			}
			if err := exec(`DELETE FROM credit_account_users WHERE provider=? AND auth_id=?`, provider, id); err != nil {
				return err
			}
			for user, n := range a.Users {
				if err := exec(`INSERT INTO credit_account_users(provider,auth_id,user_id,used) VALUES(?,?,?,?)`, provider, id, user, n); err != nil {
					return err
				}
			}
			for user, n := range a.Attempts {
				if err := exec(`INSERT INTO credit_account_attempts(provider,auth_id,user_id,attempts) VALUES(?,?,?,?)`, provider, id, user, n); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func activeKeyUser(path, hash string) (User, bool, error) {
	var u User
	var accepted bool
	err := withWorking(path, false, func(l *Ledger) error {
		k, ok := l.Keys[hash]
		u = l.Users[k.User]
		_, exists := l.Users[k.User]
		accepted = ok && exists && !k.Revoked && !u.Disabled
		return nil
	})
	return u, accepted, err
}
