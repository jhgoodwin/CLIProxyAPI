//go:build linux && cgo

package main

import (
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"time"
)

// Usage rollups are the dashboard checkpoint. They are maintained in the same
// transaction as each usage record insert (records are immutable) and each
// attempt insert or tariff change, so reports never rescan history.
const (
	dimTotal    = "total"
	dimUser     = "user"
	dimKey      = "key"
	dimProvider = "provider"
	dimModel    = "model"
	dimDay      = "day"
)

// rollupDims lists the per-group dimensions in dashboardSummary order.
var rollupDims = []string{dimUser, dimKey, dimProvider, dimModel, dimDay}

type rollupRow struct {
	Dimension, Name                                string
	Records, Failed, UnknownUsage, UnknownEstimate int64
	Input, Output, Hit, Miss, Creation             int64
	TariffAttempts                                 int64
	Estimate, Tariff                               big.Rat
}

// empty reports whether no usage record or attempt contributes to the row.
func (r *rollupRow) empty() bool { return r.Records == 0 && r.TariffAttempts == 0 }

func (r *rollupRow) add(d *rollupRow) {
	r.Records += d.Records
	r.Failed += d.Failed
	r.UnknownUsage += d.UnknownUsage
	r.UnknownEstimate += d.UnknownEstimate
	r.Input += d.Input
	r.Output += d.Output
	r.Hit += d.Hit
	r.Miss += d.Miss
	r.Creation += d.Creation
	r.TariffAttempts += d.TariffAttempts
	r.Estimate.Add(&r.Estimate, &d.Estimate)
	r.Tariff.Add(&r.Tariff, &d.Tariff)
}

func rollupName(name string) string {
	if name == "" {
		return "unknown"
	}
	return name
}

func usageDay(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.UTC().Format("2006-01-02")
}

// usageRollups returns the contribution of one usage record to every dimension.
func usageRollups(m UsageMetric) []rollupRow {
	var base rollupRow
	base.Records = 1
	if m.Failed {
		base.Failed = 1
	}
	if m.Input == nil || m.Output == nil || m.CacheHit == nil || m.CacheMiss == nil || m.CacheCreation == nil {
		base.UnknownUsage = 1
	}
	for _, pair := range []struct {
		dst   *int64
		count *int64
	}{{&base.Input, m.Input}, {&base.Output, m.Output}, {&base.Hit, m.CacheHit}, {&base.Miss, m.CacheMiss}, {&base.Creation, m.CacheCreation}} {
		if pair.count != nil {
			*pair.dst = *pair.count
		}
	}
	if m.EstimatedUSD == nil {
		base.UnknownEstimate = 1
	} else if v, err := usd(*m.EstimatedUSD); err == nil {
		base.Estimate.Set(v)
	}
	names := []string{rollupName(m.User), rollupName(m.KeyHash), rollupName(m.Provider), rollupName(m.Model), usageDay(m.RequestedAt)}
	out := make([]rollupRow, 0, 1+len(names))
	total := base
	total.Dimension = dimTotal
	out = append(out, total)
	for i, dim := range rollupDims {
		row := base
		row.Estimate.Set(&base.Estimate)
		row.Dimension, row.Name = dim, names[i]
		out = append(out, row)
	}
	return out
}

// attemptTariffRollups returns one attempt's tariff contribution. Tariffs are
// per attempt and are not grouped by day. Unparseable amounts are skipped.
func attemptTariffRollups(d Debit, sign int) []rollupRow {
	amount, err := usd(d.AmountUSD)
	if err != nil {
		return nil
	}
	count := int64(1)
	if sign < 0 {
		amount.Neg(amount)
		count = -1
	}
	out := []rollupRow{{Dimension: dimTotal}}
	for i, name := range []string{d.User, d.KeyHash, d.Provider, d.Model} {
		out = append(out, rollupRow{Dimension: rollupDims[i], Name: rollupName(name)})
	}
	for i := range out {
		out[i].Tariff.Set(amount)
		out[i].TariffAttempts = count
	}
	return out
}

// attemptRollups returns the tariff delta from prior (nil when new) to next.
func attemptRollups(prior *Debit, next Debit) []rollupRow {
	if prior != nil && prior.AmountUSD == next.AmountUSD && prior.User == next.User && prior.KeyHash == next.KeyHash && prior.Provider == next.Provider && prior.Model == next.Model {
		return nil
	}
	var out []rollupRow
	if prior != nil {
		out = attemptTariffRollups(*prior, -1)
	}
	return append(out, attemptTariffRollups(next, 1)...)
}

type rollupSink interface {
	get(dimension, name string) (*rollupRow, error)
	put(row *rollupRow) error
}

func applyRollups(sink rollupSink, deltas []rollupRow) error {
	for i := range deltas {
		row, err := sink.get(deltas[i].Dimension, deltas[i].Name)
		if err != nil {
			return err
		}
		row.add(&deltas[i])
		if err = sink.put(row); err != nil {
			return err
		}
	}
	return nil
}

type memRollups map[[2]string]*rollupRow

func (m memRollups) get(dimension, name string) (*rollupRow, error) {
	if row := m[[2]string{dimension, name}]; row != nil {
		return row, nil
	}
	row := &rollupRow{Dimension: dimension, Name: name}
	m[[2]string{dimension, name}] = row
	return row, nil
}

func (m memRollups) put(r *rollupRow) error {
	if r.empty() {
		delete(m, [2]string{r.Dimension, r.Name})
	}
	return nil
}

// sqlRollupSink caches rows touched in one transaction and writes each once.
type sqlRollupSink struct {
	tx    *sql.Tx
	cache map[[2]string]*rollupRow
}

func (s *sqlRollupSink) flush() error {
	keys := make([][2]string, 0, len(s.cache))
	for k := range s.cache {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] == keys[j][0] {
			return keys[i][1] < keys[j][1]
		}
		return keys[i][0] < keys[j][0]
	})
	for _, k := range keys {
		if err := s.write(s.cache[k]); err != nil {
			return err
		}
	}
	s.cache = nil
	return nil
}

const rollupCols = `dimension, name, records, failed, unknown_usage, unknown_estimate, input, output, cache_hit, cache_miss, cache_creation, tariff_attempts, estimate_usd, tariff_usd`

func scanRollup(row interface{ Scan(...any) error }) (*rollupRow, error) {
	r := &rollupRow{}
	var estimate, tariff string
	if err := row.Scan(&r.Dimension, &r.Name, &r.Records, &r.Failed, &r.UnknownUsage, &r.UnknownEstimate, &r.Input, &r.Output, &r.Hit, &r.Miss, &r.Creation, &r.TariffAttempts, &estimate, &tariff); err != nil {
		return nil, err
	}
	for _, pair := range []struct {
		dst  *big.Rat
		text string
	}{{&r.Estimate, estimate}, {&r.Tariff, tariff}} {
		if _, ok := pair.dst.SetString(pair.text); !ok {
			return nil, fmt.Errorf("invalid rollup amount %q", pair.text)
		}
	}
	return r, nil
}

func (s *sqlRollupSink) get(dimension, name string) (*rollupRow, error) {
	if r := s.cache[[2]string{dimension, name}]; r != nil {
		return r, nil
	}
	if s.cache == nil {
		s.cache = map[[2]string]*rollupRow{}
	}
	r, err := scanRollup(s.tx.QueryRow(`SELECT `+rollupCols+` FROM usage_rollups WHERE dimension = ? AND name = ?`, dimension, name))
	if errors.Is(err, sql.ErrNoRows) {
		r, err = &rollupRow{Dimension: dimension, Name: name}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read usage rollup: %w", err)
	}
	s.cache[[2]string{dimension, name}] = r
	return r, nil
}

func (s *sqlRollupSink) put(*rollupRow) error { return nil }

func (s *sqlRollupSink) write(r *rollupRow) error {
	if r.empty() {
		if _, err := s.tx.Exec(`DELETE FROM usage_rollups WHERE dimension = ? AND name = ?`, r.Dimension, r.Name); err != nil {
			return fmt.Errorf("write usage rollup: %w", err)
		}
		return nil
	}
	_, err := s.tx.Exec(`INSERT INTO usage_rollups (`+rollupCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (dimension, name) DO UPDATE SET records = excluded.records, tariff_attempts = excluded.tariff_attempts, failed = excluded.failed, unknown_usage = excluded.unknown_usage, unknown_estimate = excluded.unknown_estimate, input = excluded.input, output = excluded.output, cache_hit = excluded.cache_hit, cache_miss = excluded.cache_miss, cache_creation = excluded.cache_creation, estimate_usd = excluded.estimate_usd, tariff_usd = excluded.tariff_usd`,
		r.Dimension, r.Name, r.Records, r.Failed, r.UnknownUsage, r.UnknownEstimate, r.Input, r.Output, r.Hit, r.Miss, r.Creation, r.TariffAttempts, usdString(&r.Estimate), usdString(&r.Tariff))
	if err != nil {
		return fmt.Errorf("write usage rollup: %w", err)
	}
	return nil
}

// rollups returns committed rollups plus the effect of staged history writes.
func (l *Ledger) rollups() (memRollups, error) {
	out := memRollups{}
	if l.store != nil {
		rows, err := l.store.tx.Query(`SELECT ` + rollupCols + ` FROM usage_rollups`)
		if err != nil {
			return nil, fmt.Errorf("read usage rollups: %w", err)
		}
		defer closeRows(rows)
		for rows.Next() {
			r, err := scanRollup(rows)
			if err != nil {
				return nil, err
			}
			out[[2]string{r.Dimension, r.Name}] = r
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
	}
	for _, id := range sortedKeys(l.stage.attempts) {
		prior, found, err := l.storedAttempt(id)
		if err != nil {
			return nil, err
		}
		var p *Debit
		if found {
			p = &prior
		}
		if err = applyRollups(out, attemptRollups(p, l.stage.attempts[id])); err != nil {
			return nil, err
		}
	}
	for k, m := range l.stage.usage {
		if l.store != nil {
			var one int
			err := l.store.tx.QueryRow(`SELECT 1 FROM usage_records WHERE attempt_id = ? AND record_id = ?`, k.attempt, k.record).Scan(&one)
			if err == nil {
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		if err := applyRollups(out, usageRollups(m)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Ledger timestamps are stored in UTC with fixed-width nanoseconds so text
// order equals time order and values round-trip exactly.
const ledgerTimeLayout = "2006-01-02T15:04:05.000000000Z"

var ledgerNow = time.Now

func formatLedgerTime(t time.Time) string { return t.UTC().Format(ledgerTimeLayout) }

func parseLedgerTime(s string) time.Time {
	t, err := time.Parse(ledgerTimeLayout, s)
	if err != nil {
		return time.Time{}
	}
	if t.IsZero() {
		return time.Time{}
	}
	return t
}
