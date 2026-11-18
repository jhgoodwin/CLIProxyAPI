//go:build linux && cgo

package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
)

// writeTestLedger creates a SQLite ledger at path from l, including staged history.
func writeTestLedger(t *testing.T, path string, l *Ledger) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	normalizeLedger(l)
	if err := createLedger(path, l); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeLedgerDBs)
}

// writeTestLedgerJSON creates a SQLite ledger from a legacy JSON document.
func writeTestLedgerJSON(t *testing.T, path, doc string) {
	t.Helper()
	var legacy legacyLedger
	if err := json.Unmarshal([]byte(doc), &legacy); err != nil {
		t.Fatal(err)
	}
	l := cloneLedger(&legacy.Ledger)
	for id, d := range legacy.Debits {
		l.putAttempt(id, d)
	}
	for _, m := range legacy.Metrics {
		l.putUsage(m)
	}
	writeTestLedger(t, path, l)
}

// testAttempts returns every stored and staged attempt visible to l.
func testAttempts(t *testing.T, l *Ledger) map[string]Debit {
	t.Helper()
	out := map[string]Debit{}
	if l.store != nil {
		rows, err := l.store.Query(`SELECT attempt_id FROM attempts`)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		closeRows(rows)
		for _, id := range ids {
			d, _, err := l.storedAttempt(id)
			if err != nil {
				t.Fatal(err)
			}
			out[id] = d
		}
	}
	for id, d := range l.stage.attempts {
		out[id] = d
	}
	return out
}

func testMetricRows(t *testing.T, l *Ledger) []UsageMetric {
	t.Helper()
	rows, err := metricRows(l)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func testResetAudit(t *testing.T, l *Ledger) []QuotaResetAudit {
	t.Helper()
	audit, err := l.resetAudit()
	if err != nil {
		t.Fatal(err)
	}
	return audit
}

func testSummary(t *testing.T, l *Ledger) dashboardData {
	t.Helper()
	d, err := dashboardSummary(l)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func testAttempt(t *testing.T, l *Ledger, id string) (Debit, bool) {
	t.Helper()
	d, ok, err := l.attempt(id)
	if err != nil {
		t.Fatal(err)
	}
	return d, ok
}

// ledgerDump renders every table's rows in key order, so tests can compare
// logical ledger contents independent of SQLite page layout.
func ledgerDump(t *testing.T, path string) []byte {
	t.Helper()
	var b strings.Builder
	if err := withLedger(path, false, func(l *Ledger) error {
		tables, err := l.store.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
		if err != nil {
			return err
		}
		var names []string
		for tables.Next() {
			var name string
			if err = tables.Scan(&name); err != nil {
				return err
			}
			names = append(names, name)
		}
		closeRows(tables)
		for _, name := range names {
			rows, err := l.store.Query(`SELECT * FROM ` + name + ` ORDER BY 1, 2`)
			if err != nil {
				rows, err = l.store.Query(`SELECT * FROM ` + name + ` ORDER BY 1`)
			}
			if err != nil {
				return err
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
					closeRows(rows)
					return err
				}
				fmt.Fprintf(&b, "  %v\n", values)
			}
			closeRows(rows)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return []byte(b.String())
}
