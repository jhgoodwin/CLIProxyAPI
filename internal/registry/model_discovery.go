package registry

import (
	"sort"
	"strings"
	"time"
)

// FieldProvenance contains only public-safe source facts, never route identity.
type FieldProvenance struct {
	Source         string    `json:"source"`
	FetchedAt      time.Time `json:"fetched_at,omitempty"`
	SourceRevision string    `json:"source_revision,omitempty"`
	Stale          bool      `json:"stale"`
}

// DiscoveryMetadata is separate from runtime defaults and request semantics.
// A non-nil Capabilities is authoritative: absent fields remain unknown.
type DiscoveryMetadata struct {
	Capabilities *DiscoveryCapabilities
	Provenance   map[string]FieldProvenance
	Coverage     *DiscoveryCoverage
}
type DiscoveryCapabilities struct {
	Operations          []string
	ContextWindow       int
	MaxOutputTokens     int
	InputTokenLimit     int
	InputModalities     []string
	OutputModalities    []string
	SupportedParameters []string
	Reasoning           *DiscoveryReasoning
	// SupportedReasoningLevels preserves direct allowlists without asserting thinking support.
	SupportedReasoningLevels []string
}
type DiscoveryReasoning struct {
	Supported    bool
	CanDisable   *bool
	EffortLevels []string
	TokenBudget  *DiscoveryTokenBudget
}
type DiscoveryTokenBudget struct {
	Min            int
	Max            int
	DynamicAllowed bool
}
type DiscoveryCoverage struct {
	RouteCount    int      `json:"route_count"`
	KnownFields   []string `json:"known_fields"`
	UnknownFields []string `json:"unknown_fields"`
}

func cloneDiscoveryMetadata(m *DiscoveryMetadata) *DiscoveryMetadata {
	if m == nil {
		return nil
	}
	c := *m
	if m.Capabilities != nil {
		v := *m.Capabilities
		v.Operations = cloneDiscoveryStrings(v.Operations)
		v.InputModalities = cloneDiscoveryStrings(v.InputModalities)
		v.OutputModalities = cloneDiscoveryStrings(v.OutputModalities)
		v.SupportedParameters = cloneDiscoveryStrings(v.SupportedParameters)
		v.Reasoning = cloneDiscoveryReasoning(v.Reasoning)
		v.SupportedReasoningLevels = cloneDiscoveryStrings(v.SupportedReasoningLevels)
		c.Capabilities = &v
	}
	if m.Provenance != nil {
		c.Provenance = make(map[string]FieldProvenance, len(m.Provenance))
		for k, v := range m.Provenance {
			c.Provenance[k] = v
		}
	}
	if m.Coverage != nil {
		v := *m.Coverage
		v.KnownFields = cloneDiscoveryStrings(v.KnownFields)
		v.UnknownFields = cloneDiscoveryStrings(v.UnknownFields)
		c.Coverage = &v
	}
	return &c
}
func cloneDiscoveryStrings(v []string) []string {
	if v == nil {
		return nil
	}
	return append([]string{}, v...)
}
func cloneDiscoveryReasoning(r *DiscoveryReasoning) *DiscoveryReasoning {
	if r == nil {
		return nil
	}
	c := *r
	c.EffortLevels = cloneDiscoveryStrings(r.EffortLevels)
	if r.CanDisable != nil {
		v := *r.CanDisable
		c.CanDisable = &v
	}
	if r.TokenBudget != nil {
		v := *r.TokenBudget
		c.TokenBudget = &v
	}
	return &c
}

// DiscoveryCapabilitiesForModel returns an isolated established-capability view.
// Legacy metadata remains usable, but never acquires invented source provenance.
func DiscoveryCapabilitiesForModel(m *ModelInfo) *DiscoveryCapabilities {
	if m == nil {
		return &DiscoveryCapabilities{}
	}
	if m.DiscoveryMetadata != nil && m.DiscoveryMetadata.Capabilities != nil {
		return cloneDiscoveryMetadata(m.DiscoveryMetadata).Capabilities
	}
	c := &DiscoveryCapabilities{Operations: cloneDiscoveryStrings(m.Operations), ContextWindow: m.ContextLength, MaxOutputTokens: m.MaxCompletionTokens, InputTokenLimit: m.InputTokenLimit, InputModalities: cloneDiscoveryStrings(m.SupportedInputModalities), OutputModalities: cloneDiscoveryStrings(m.SupportedOutputModalities), SupportedParameters: cloneDiscoveryStrings(m.SupportedParameters)}
	if m.MaxContextLength > 0 {
		c.ContextWindow = m.MaxContextLength
	}
	if c.MaxOutputTokens <= 0 {
		c.MaxOutputTokens = m.OutputTokenLimit
	}
	if t := m.Thinking; t != nil && !m.SyntheticThinking {
		disable := t.ZeroAllowed
		for _, l := range t.Levels {
			if strings.EqualFold(strings.TrimSpace(l), "none") {
				disable = true
			}
		}
		c.Reasoning = &DiscoveryReasoning{Supported: true, CanDisable: &disable, EffortLevels: cloneDiscoveryStrings(t.Levels)}
		if t.Min > 0 || t.Max > 0 {
			c.Reasoning.TokenBudget = &DiscoveryTokenBudget{Min: t.Min, Max: t.Max, DynamicAllowed: t.DynamicAllowed}
		}
	}
	return c
}

// GetAvailableDiscoveryModelInfos preserves global inventory visibility while
// intersecting every eligible client route, including recoverable quota routes.
func (r *ModelRegistry) GetAvailableDiscoveryModelInfos() []*ModelInfo {
	r.mutex.RLock()
	defer r.mutex.RUnlock()
	result := make([]*ModelInfo, 0, len(r.models))
	now := time.Now()
	for id, registration := range r.models {
		available, _ := modelRegistrationAvailability(registration, now)
		if !available || registration.Info == nil {
			continue
		}
		var routes []*ModelInfo
		clients := make([]string, 0, len(r.clientModelInfos))
		for client := range r.clientModelInfos {
			clients = append(clients, client)
		}
		sort.Strings(clients)
		for _, client := range clients {
			infos := r.clientModelInfos[client]
			if info := infos[id]; info != nil {
				if reason, suspended := registration.SuspendedClients[client]; suspended && !isQuotaSuspension(reason) {
					continue
				}
				routes = append(routes, info)
			}
		}
		if len(routes) == 0 {
			continue
		}
		model := cloneModelInfo(registration.Info)
		model.DiscoveryMetadata = ConservativeDiscoveryMetadata(routes)
		result = append(result, model)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

// ConservativeDiscoveryMetadata combines established facts without unioning
// capabilities or using a known route to fill another route's unknown field.
func ConservativeDiscoveryMetadata(routes []*ModelInfo) *DiscoveryMetadata {
	out := &DiscoveryMetadata{Capabilities: &DiscoveryCapabilities{}, Provenance: map[string]FieldProvenance{}, Coverage: &DiscoveryCoverage{RouteCount: len(routes), KnownFields: []string{}, UnknownFields: []string{}}}
	if len(routes) == 0 {
		return out
	}
	c := DiscoveryCapabilitiesForModel(routes[0])
	c.SupportedReasoningLevels = discoveryReasoningLevels(c)
	out.Capabilities = c
	for _, m := range routes[1:] {
		v := DiscoveryCapabilitiesForModel(m)
		c.ContextWindow = minKnownLimit(c.ContextWindow, v.ContextWindow)
		c.MaxOutputTokens = minKnownLimit(c.MaxOutputTokens, v.MaxOutputTokens)
		c.InputTokenLimit = minKnownLimit(c.InputTokenLimit, v.InputTokenLimit)
		c.Operations = intersectDiscovery(c.Operations, v.Operations)
		c.InputModalities = intersectDiscovery(c.InputModalities, v.InputModalities)
		c.OutputModalities = intersectDiscovery(c.OutputModalities, v.OutputModalities)
		c.SupportedParameters = intersectDiscovery(c.SupportedParameters, v.SupportedParameters)
		c.SupportedReasoningLevels = intersectDiscovery(c.SupportedReasoningLevels, discoveryReasoningLevels(v))
		c.Reasoning = intersectReasoning(c.Reasoning, v.Reasoning)
	}
	// Unknown routes cannot restore a chat fallback after another eligible route
	// has explicitly excluded chat. Scan originals so this is order independent.
	if c.Operations == nil {
		for _, route := range routes {
			operations := DiscoveryCapabilitiesForModel(route).Operations
			if operations == nil {
				continue
			}
			hasChat := false
			for _, operation := range operations {
				hasChat = hasChat || strings.EqualFold(strings.TrimSpace(operation), "chat")
			}
			if !hasChat {
				c.Operations = []string{}
				break
			}
		}
	}
	// Preserve established text exclusions even when other routes are unknown.
	// Never turn a partial positive claim into universal modality support.
	for _, route := range routes {
		v := DiscoveryCapabilitiesForModel(route)
		for _, field := range []struct {
			aggregate *[]string
			known     []string
		}{
			{&c.InputModalities, v.InputModalities}, {&c.OutputModalities, v.OutputModalities},
		} {
			if *field.aggregate != nil || field.known == nil {
				continue
			}
			hasText := false
			for _, modality := range field.known {
				hasText = hasText || strings.EqualFold(strings.TrimSpace(modality), "text")
			}
			if !hasText {
				*field.aggregate = []string{}
			}
		}
	}
	fields := []struct {
		name  string
		known bool
	}{{"operations", c.Operations != nil}, {"context_window", c.ContextWindow > 0}, {"max_output_tokens", c.MaxOutputTokens > 0}, {"input_token_limit", c.InputTokenLimit > 0}, {"input_modalities", c.InputModalities != nil}, {"output_modalities", c.OutputModalities != nil}, {"supported_parameters", len(c.SupportedParameters) > 0}, {"reasoning", c.Reasoning != nil}}
	for _, field := range fields {
		if !field.known {
			out.Coverage.UnknownFields = append(out.Coverage.UnknownFields, field.name)
			continue
		}
		out.Coverage.KnownFields = append(out.Coverage.KnownFields, field.name)
		var combined FieldProvenance
		for i, m := range routes {
			p := FieldProvenance{Source: "unknown"}
			if m != nil && m.DiscoveryMetadata != nil {
				if v, ok := m.DiscoveryMetadata.Provenance[field.name]; ok {
					p = SafeFieldProvenance(v)
				}
			}
			if i == 0 {
				combined = p
				continue
			}
			if combined.Source != p.Source {
				combined.Source = "mixed"
			}
			if combined.SourceRevision != p.SourceRevision {
				combined.SourceRevision = ""
			}
			if p.FetchedAt.IsZero() || (!combined.FetchedAt.IsZero() && p.FetchedAt.Before(combined.FetchedAt)) {
				combined.FetchedAt = p.FetchedAt
			}
			combined.Stale = combined.Stale || p.Stale
		}
		out.Provenance[field.name] = combined
	}
	return out
}

// Resolve each route before intersection: aggregate fallback could restore a
// claim that another eligible route left unknown.
func discoveryReasoningLevels(c *DiscoveryCapabilities) []string {
	if c.SupportedReasoningLevels != nil {
		return cloneDiscoveryStrings(c.SupportedReasoningLevels)
	}
	if c.Reasoning == nil {
		return nil
	}
	if !c.Reasoning.Supported {
		return []string{}
	}
	return cloneDiscoveryStrings(c.Reasoning.EffortLevels)
}

func minKnownLimit(a, b int) int {
	if a <= 0 || b <= 0 {
		return 0
	}
	if a < b {
		return a
	}
	return b
}
func intersectDiscovery(a, b []string) []string {
	if a == nil || b == nil {
		return nil
	}
	set := map[string]bool{}
	for _, v := range b {
		set[strings.ToLower(strings.TrimSpace(v))] = true
	}
	out := []string{}
	seen := map[string]bool{}
	for _, v := range a {
		key := strings.ToLower(strings.TrimSpace(v))
		if key != "" && set[key] && !seen[key] {
			out = append(out, v)
			seen[key] = true
		}
	}
	return out
}
func intersectReasoning(a, b *DiscoveryReasoning) *DiscoveryReasoning {
	if a == nil || b == nil || a.Supported != b.Supported {
		return nil
	}
	c := cloneDiscoveryReasoning(a)
	if a.CanDisable == nil || b.CanDisable == nil {
		c.CanDisable = nil
	} else {
		v := *a.CanDisable && *b.CanDisable
		c.CanDisable = &v
	}
	c.EffortLevels = intersectDiscovery(a.EffortLevels, b.EffortLevels)
	if a.TokenBudget == nil || b.TokenBudget == nil {
		c.TokenBudget = nil
	} else {
		if b.TokenBudget.Min > c.TokenBudget.Min {
			c.TokenBudget.Min = b.TokenBudget.Min
		}
		if b.TokenBudget.Max < c.TokenBudget.Max {
			c.TokenBudget.Max = b.TokenBudget.Max
		}
		c.TokenBudget.DynamicAllowed = a.TokenBudget.DynamicAllowed && b.TokenBudget.DynamicAllowed
		if c.TokenBudget.Max < c.TokenBudget.Min {
			c.TokenBudget = nil
		}
	}
	return c
}

// SafeFieldProvenance rejects arbitrary source labels and URL-like revisions.
func SafeFieldProvenance(p FieldProvenance) FieldProvenance {
	switch p.Source {
	case "provider-api", "maintained-catalog", "admin", "administrator", "client-template", "default", "unknown", "mixed":
	default:
		p.Source = "unknown"
	}
	if len(p.SourceRevision) > 128 {
		p.SourceRevision = ""
	}
	for _, r := range p.SourceRevision {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:-", r)) {
			p.SourceRevision = ""
			break
		}
	}
	return p
}
