package api

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// clientQuotaAccount is a masked, client-safe view of one upstream account.
// It never carries credential IDs, labels, emails, file names, or secrets.
type clientQuotaAccount struct {
	Name             string              `json:"name"`
	Provider         string              `json:"provider"`
	Status           string              `json:"status"`
	RecoverInSeconds int64               `json:"recover_in_seconds,omitempty"`
	Plan             string              `json:"plan,omitempty"`
	ObservedAt       *time.Time          `json:"observed_at,omitempty"`
	Windows          []clientQuotaWindow `json:"windows"`
	Credits          *clientQuotaCredits `json:"credits,omitempty"`
	Display          string              `json:"display"`
}

type clientQuotaWindow struct {
	Label            string     `json:"label"`
	RemainingPercent float64    `json:"remaining_percent"`
	ResetAt          *time.Time `json:"reset_at,omitempty"`
	ResetInSeconds   *int64     `json:"reset_in_seconds,omitempty"`
	// ResetPassed reports that the window reset after the last observation, so
	// the remaining percentage is presumed full until the next response.
	ResetPassed bool `json:"reset_passed,omitempty"`
}

type clientQuotaCredits struct {
	Balance   *float64 `json:"balance,omitempty"`
	Unlimited bool     `json:"unlimited,omitempty"`
}

// clientQuotaSummary handles GET /v1/quota. It reports passive quota
// observations for every enabled upstream account under masked names such as
// "Codex #1". It performs no upstream calls.
func (s *Server) clientQuotaSummary(c *gin.Context) {
	if s == nil || s.handlers == nil || s.handlers.AuthManager == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"message": "auth manager unavailable", "type": "server_error"}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"accounts": buildClientQuotaAccounts(s.handlers.AuthManager.List(), time.Now())})
}

func buildClientQuotaAccounts(auths []*auth.Auth, now time.Time) []clientQuotaAccount {
	enabled := make([]*auth.Auth, 0, len(auths))
	for _, a := range auths {
		if a != nil && !a.Disabled && a.Status != auth.StatusDisabled {
			enabled = append(enabled, a)
		}
	}
	sort.Slice(enabled, func(i, j int) bool {
		pi, pj := clientQuotaProvider(enabled[i]), clientQuotaProvider(enabled[j])
		if pi != pj {
			return pi < pj
		}
		return enabled[i].ID < enabled[j].ID
	})
	counts := map[string]int{}
	out := make([]clientQuotaAccount, 0, len(enabled))
	for _, a := range enabled {
		provider := clientQuotaProvider(a)
		counts[provider]++
		out = append(out, clientQuotaAccountFor(a, provider, counts[provider], now))
	}
	return out
}

func clientQuotaProvider(a *auth.Auth) string {
	provider := strings.ToLower(strings.TrimSpace(a.Provider))
	if a.Attributes != nil {
		if compat := strings.TrimSpace(a.Attributes["compat_name"]); compat != "" {
			provider = strings.ToLower(compat)
		}
	}
	if provider == "" {
		return "unknown"
	}
	return provider
}

func clientQuotaAccountFor(a *auth.Auth, provider string, number int, now time.Time) clientQuotaAccount {
	signals := make(map[string]string, len(a.Quota.Signals))
	for k, v := range a.Quota.Signals {
		signals[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	observed := a.Quota.ObservedAt
	account := clientQuotaAccount{
		Name:     fmt.Sprintf("%s #%d", clientQuotaProviderTitle(provider), number),
		Provider: provider,
		Status:   "ok",
		Windows:  clientQuotaWindows(signals, observed, now),
		Credits:  clientQuotaCreditsFrom(signals),
	}
	if !observed.IsZero() {
		t := observed.UTC()
		account.ObservedAt = &t
	}
	if plan := signals["x-codex-plan-type"]; plan != "" {
		account.Plan = plan
	} else if plan = signals["plan"]; plan != "" {
		account.Plan = plan
	}
	switch {
	case a.Quota.Exceeded && a.Quota.NextRecoverAt.After(now):
		account.Status = "cooldown"
		account.RecoverInSeconds = int64(math.Ceil(a.Quota.NextRecoverAt.Sub(now).Seconds()))
	case a.Unavailable && a.NextRetryAfter.After(now):
		account.Status = "cooldown"
		account.RecoverInSeconds = int64(math.Ceil(a.NextRetryAfter.Sub(now).Seconds()))
	case a.Status == auth.StatusError || a.Unavailable:
		account.Status = "error"
	}
	account.Display = clientQuotaDisplay(account)
	return account
}

func clientQuotaProviderTitle(provider string) string {
	switch provider {
	case "codex":
		return "Codex"
	case "claude":
		return "Claude"
	case "devin":
		return "Devin"
	case "gemini":
		return "Gemini"
	case "antigravity":
		return "Antigravity"
	case "xai":
		return "xAI"
	}
	return provider
}

// clientQuotaWindows normalizes Codex, Claude, Devin, and generic
// x-ratelimit-* observations into remaining-percentage windows.
func clientQuotaWindows(signals map[string]string, observed, now time.Time) []clientQuotaWindow {
	var windows []clientQuotaWindow
	add := func(label string, remaining float64, reset time.Time) {
		w := clientQuotaWindow{Label: label, RemainingPercent: math.Round(math.Max(0, math.Min(100, remaining))*10) / 10}
		if !reset.IsZero() {
			r := reset.UTC()
			w.ResetAt = &r
			in := int64(math.Ceil(reset.Sub(now).Seconds()))
			if in <= 0 {
				in = 0
				w.ResetPassed = true
				w.RemainingPercent = 100
			}
			w.ResetInSeconds = &in
		}
		windows = append(windows, w)
	}

	for key, value := range signals {
		// Codex: x-codex[-<limit>]-(primary|secondary)-used-percent
		if strings.HasPrefix(key, "x-codex-") && strings.HasSuffix(key, "-used-percent") {
			used, err := strconv.ParseFloat(value, 64)
			if err != nil {
				continue
			}
			prefix := strings.TrimSuffix(key, "-used-percent")
			namespace := strings.TrimSuffix(strings.TrimSuffix(prefix, "-primary"), "-secondary")
			if namespace == prefix {
				continue
			}
			label := clientQuotaMinutesLabel(signals[prefix+"-window-minutes"], strings.TrimPrefix(prefix, namespace+"-"))
			if namespace != "x-codex" {
				name := signals[namespace+"-limit-name"]
				if name == "" {
					name = strings.TrimPrefix(strings.TrimPrefix(namespace, "x-codex-"), "additional-")
				}
				label = name + " " + label
			}
			add(label, 100-used, clientQuotaReset(signals[prefix+"-reset-at"], signals[prefix+"-reset-after-seconds"], observed))
			continue
		}
		// Claude: anthropic-ratelimit-unified-<window>-utilization (0..1)
		if strings.HasPrefix(key, "anthropic-ratelimit-unified-") && strings.HasSuffix(key, "-utilization") {
			prefix := strings.TrimSuffix(key, "-utilization")
			if strings.Contains(prefix, "overage") {
				continue
			}
			used, err := strconv.ParseFloat(value, 64)
			if err != nil {
				continue
			}
			label := strings.TrimPrefix(prefix, "anthropic-ratelimit-unified-")
			switch label {
			case "7d":
				label = "week"
			case "1d":
				label = "day"
			}
			add(label, 100-used*100, clientQuotaReset(signals[prefix+"-reset"], "", observed))
		}
	}

	// Devin: daily/weekly remaining percentages.
	for _, item := range []struct{ prefix, label string }{{"daily", "day"}, {"weekly", "week"}} {
		raw := strings.TrimSuffix(signals[item.prefix+"_quota_remaining_percent"], "%")
		if remaining, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil {
			add(item.label, remaining, clientQuotaReset(signals[item.prefix+"_quota_reset_at"], "", observed))
		}
	}

	// Generic OpenAI-style counters.
	for _, suffix := range []string{"", "-requests", "-tokens"} {
		remaining, errRemaining := strconv.ParseFloat(signals["x-ratelimit-remaining"+suffix], 64)
		limit, errLimit := strconv.ParseFloat(signals["x-ratelimit-limit"+suffix], 64)
		if errRemaining != nil || errLimit != nil || limit <= 0 {
			continue
		}
		label := strings.TrimPrefix(suffix, "-")
		if label == "" {
			label = "rate"
		}
		add(label, remaining/limit*100, clientQuotaReset(signals["x-ratelimit-reset"+suffix], "", observed))
	}

	sort.SliceStable(windows, func(i, j int) bool { return windows[i].Label < windows[j].Label })
	return windows
}

func clientQuotaMinutesLabel(rawMinutes, fallback string) string {
	minutes, err := strconv.ParseInt(rawMinutes, 10, 64)
	if err != nil || minutes <= 0 {
		return fallback
	}
	switch {
	case minutes == 10080:
		return "week"
	case minutes == 1440:
		return "day"
	case minutes%60 == 0:
		return fmt.Sprintf("%dh", minutes/60)
	}
	return fmt.Sprintf("%dm", minutes)
}

// clientQuotaReset accepts unix seconds, RFC3339, Go durations, or relative
// seconds. Small integers are treated as seconds after the observation.
func clientQuotaReset(at, after string, observed time.Time) time.Time {
	if observed.IsZero() {
		observed = time.Now()
	}
	at = strings.TrimSpace(at)
	if n, err := strconv.ParseFloat(at, 64); err == nil && n > 0 {
		if n >= 1e9 {
			return time.Unix(int64(n), 0)
		}
		return observed.Add(time.Duration(n * float64(time.Second)))
	}
	if t, err := time.Parse(time.RFC3339, at); err == nil {
		return t
	}
	if d, err := time.ParseDuration(at); err == nil && d > 0 {
		return observed.Add(d)
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(after), 10, 64); err == nil && n >= 0 {
		return observed.Add(time.Duration(n) * time.Second)
	}
	return time.Time{}
}

func clientQuotaCreditsFrom(signals map[string]string) *clientQuotaCredits {
	if unlimited, err := strconv.ParseBool(signals["x-codex-credits-unlimited"]); err == nil && unlimited {
		return &clientQuotaCredits{Unlimited: true}
	}
	if balance, err := strconv.ParseFloat(signals["x-codex-credits-balance"], 64); err == nil {
		return &clientQuotaCredits{Balance: &balance}
	}
	if has, err := strconv.ParseBool(signals["x-codex-credits-has-credits"]); err == nil && !has {
		zero := 0.0
		return &clientQuotaCredits{Balance: &zero}
	}
	return nil
}

func clientQuotaDisplay(a clientQuotaAccount) string {
	parts := make([]string, 0, len(a.Windows)+2)
	for _, w := range a.Windows {
		part := fmt.Sprintf("%s%%/%s", strconv.FormatFloat(w.RemainingPercent, 'f', -1, 64), w.Label)
		switch {
		case w.ResetPassed:
			part += " (reset since last seen)"
		case w.ResetInSeconds != nil:
			part += fmt.Sprintf(" (reset %shrs)", strconv.FormatFloat(math.Round(float64(*w.ResetInSeconds)/360)/10, 'f', -1, 64))
		}
		parts = append(parts, part)
	}
	if a.Credits != nil {
		if a.Credits.Unlimited {
			parts = append(parts, "unlimited credits")
		} else if a.Credits.Balance != nil {
			parts = append(parts, strconv.FormatFloat(*a.Credits.Balance, 'f', -1, 64)+" credits")
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "no quota observed yet")
	}
	switch a.Status {
	case "cooldown":
		parts = append(parts, fmt.Sprintf("cooling down %shrs", strconv.FormatFloat(math.Round(float64(a.RecoverInSeconds)/360)/10, 'f', -1, 64)))
	case "error":
		parts = append(parts, "unavailable")
	}
	return a.Name + " " + strings.Join(parts, ", ")
}
