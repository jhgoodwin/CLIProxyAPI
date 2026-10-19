//go:build linux && cgo

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
)

type AccountAlias struct {
	Provider string `json:"provider"`
	AuthID   string `json:"auth_id"`
}
type NamedPoolSnapshot struct {
	Provider         string   `json:"provider"`
	AccountSelectors []string `json:"account_selectors"`
}
type Ledger struct {
	NamedPools    map[string]NamedPoolSnapshot `json:"named_pools,omitempty"`
	PoolMembers   map[string]map[string]bool   `json:"pool_members,omitempty"`
	Accounts      map[string]AccountAlias      `json:"accounts,omitempty"`
	CreditPools   map[string]CreditPoolState   `json:"credit_pools,omitempty"`
	Users         map[string]User              `json:"users"`
	Keys          map[string]Key               `json:"keys"`
	Pools         map[string]PoolWindow        `json:"pools,omitempty"`
	ReportedPools map[string]ReportedPoolState `json:"reported_pools,omitempty"`

	// History (attempts and usage records) is never loaded in full. Reads go
	// through the open transaction; writes are staged and flushed at commit.
	scopes map[string]string
	store  *ledgerTx
	stage  ledgerStage
}
type User struct {
	Providers      []string          `json:"providers"`
	CreditShares   map[string]string `json:"credit_shares,omitempty"`
	PoolShares     map[string]string `json:"pool_shares,omitempty"`
	LimitUSD       string            `json:"limit_usd"`
	SpentUSD       string            `json:"spent_usd"`
	Disabled       bool              `json:"disabled"`
	OverageBlocked bool              `json:"overage_blocked,omitempty"`
}
type Key struct {
	Label   string `json:"label,omitempty"`
	User    string `json:"user"`
	Revoked bool   `json:"revoked"`
	// scope caches the stored api_keys.scope column; empty means "derive
	// from the hash" (new keys). It is never serialized.
	scope string
}

// Debit is one admitted execution attempt (stored in the attempts table).
type Debit struct {
	IdentityOnly  bool            `json:"identity_only,omitempty"`
	User          string          `json:"user"`
	AmountUSD     string          `json:"amount_usd"`
	InputUSD      string          `json:"input_usd,omitempty"`
	OutputUSD     string          `json:"output_usd,omitempty"`
	ActualUSD     string          `json:"actual_usd,omitempty"`
	Model         string          `json:"model,omitempty"`
	Provider      string          `json:"provider,omitempty"`
	Settled       bool            `json:"settled,omitempty"`
	Events        map[string]bool `json:"events,omitempty"`
	KeyHash       string          `json:"key_hash,omitempty"`
	EstimateRates MetricRates     `json:"estimate_rates,omitempty"`
}

func emptyLedger() *Ledger {
	return &Ledger{NamedPools: map[string]NamedPoolSnapshot{}, PoolMembers: map[string]map[string]bool{}, Accounts: map[string]AccountAlias{}, CreditPools: map[string]CreditPoolState{}, Users: map[string]User{}, Keys: map[string]Key{}, Pools: map[string]PoolWindow{}, ReportedPools: map[string]ReportedPoolState{}}
}

func cloneEvents(in map[string]bool) map[string]bool {
	if in == nil {
		return nil
	}
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// cloneLedger deep-copies policy state and staged history writes. The clone
// shares the open transaction, so trials can read history and either be
// published with *l = *clone or discarded without leaking staged writes.
func cloneLedger(in *Ledger) *Ledger {
	out := emptyLedger()
	out.store = in.store
	out.stage = in.stage.clone()
	for name, p := range in.NamedPools {
		p.AccountSelectors = append([]string(nil), p.AccountSelectors...)
		out.NamedPools[name] = p
	}
	for pool, members := range in.PoolMembers {
		copy := map[string]bool{}
		for id, yes := range members {
			copy[id] = yes
		}
		out.PoolMembers[pool] = copy
	}
	for name, a := range in.Accounts {
		out.Accounts[name] = a
	}
	for provider, pool := range in.CreditPools {
		accounts := map[string]CreditAccountState{}
		for id, a := range pool.Accounts {
			a.Attempts = cloneCounts(a.Attempts)
			users := map[string]string{}
			for user, used := range a.Users {
				users[user] = used
			}
			a.Users = users
			accounts[id] = a
		}
		pool.Accounts = accounts
		out.CreditPools[provider] = pool
	}
	for k, v := range in.Users {
		if v.CreditShares != nil {
			shares := map[string]string{}
			for p, s := range v.CreditShares {
				shares[p] = s
			}
			v.CreditShares = shares
		}
		v.Providers = append([]string(nil), v.Providers...)
		if v.PoolShares != nil {
			shares := make(map[string]string, len(v.PoolShares))
			for provider, share := range v.PoolShares {
				shares[provider] = share
			}
			v.PoolShares = shares
		}
		out.Users[k] = v
	}
	for k, v := range in.Keys {
		out.Keys[k] = v
	}
	for k, v := range in.Pools {
		if v.Users != nil {
			users := make(map[string]int64, len(v.Users))
			for user, consumed := range v.Users {
				users[user] = consumed
			}
			v.Users = users
		}
		out.Pools[k] = v
	}
	for provider, pool := range in.ReportedPools {
		if pool.Seeds != nil {
			seeds := make(map[string]ReportedQuotaSeed, len(pool.Seeds))
			for id, seed := range pool.Seeds {
				signals := make(map[string]string, len(seed.Signals))
				for key, value := range seed.Signals {
					signals[key] = value
				}
				seed.Signals = signals
				seeds[id] = seed
			}
			pool.Seeds = seeds
		}
		if pool.Accounts != nil {
			accounts := make(map[string]ReportedAccountState, len(pool.Accounts))
			for id, account := range pool.Accounts {
				if account.Windows != nil {
					windows := make(map[string]ReportedWindowState, len(account.Windows))
					for key, window := range account.Windows {
						window.Attempts = cloneCounts(window.Attempts)
						if window.Users != nil {
							users := make(map[string]int64, len(window.Users))
							for user, consumed := range window.Users {
								users[user] = consumed
							}
							window.Users = users
						}
						windows[key] = window
					}
					account.Windows = windows
				}
				accounts[id] = account
			}
			pool.Accounts = accounts
		}
		out.ReportedPools[provider] = pool
	}
	return out
}

func KeyHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// usd accepts canonical, non-negative base-10 USD values without exponent notation.
func usd(s string) (*big.Rat, error) {
	if s == "" || strings.TrimSpace(s) != s || strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-") || strings.ContainsAny(s, "eE") {
		return nil, errors.New("USD amount must be a non-negative decimal")
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 || parts[0] == "" {
		return nil, errors.New("invalid USD decimal")
	}
	for _, p := range parts {
		if p == "" {
			return nil, errors.New("invalid USD decimal")
		}
		for _, r := range p {
			if r < '0' || r > '9' {
				return nil, errors.New("invalid USD decimal")
			}
		}
	}
	if len(parts[0]) > 1 && parts[0][0] == '0' {
		return nil, errors.New("USD decimal is not canonical")
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, errors.New("invalid USD decimal")
	}
	return r, nil
}

// usdString emits an exact finite base-10 representation, trimming insignificant zeroes.
func usdString(r *big.Rat) string {
	if r == nil || r.Sign() == 0 {
		return "0"
	}
	n, d := new(big.Int).Set(r.Num()), new(big.Int).Set(r.Denom())
	twos, fives := 0, 0
	for new(big.Int).Mod(d, big.NewInt(2)).Sign() == 0 {
		d.Div(d, big.NewInt(2))
		twos++
	}
	for new(big.Int).Mod(d, big.NewInt(5)).Sign() == 0 {
		d.Div(d, big.NewInt(5))
		fives++
	}
	if d.Cmp(big.NewInt(1)) != 0 {
		return r.FloatString(18)
	}
	scale := twos
	if fives > scale {
		scale = fives
	}
	if twos < scale {
		n.Mul(n, new(big.Int).Exp(big.NewInt(2), big.NewInt(int64(scale-twos)), nil))
	}
	if fives < scale {
		n.Mul(n, new(big.Int).Exp(big.NewInt(5), big.NewInt(int64(scale-fives)), nil))
	}
	neg := n.Sign() < 0
	n.Abs(n)
	digits := n.String()
	if scale > 0 {
		for len(digits) <= scale {
			digits = "0" + digits
		}
		digits = digits[:len(digits)-scale] + "." + digits[len(digits)-scale:]
		digits = strings.TrimRight(strings.TrimRight(digits, "0"), ".")
	}
	if neg {
		return "-" + digits
	}
	return digits
}

func cloneCounts(in map[string]int64) map[string]int64 {
	if in == nil {
		return nil
	}
	out := map[string]int64{}
	for k, v := range in {
		out[k] = v
	}
	return out
}
