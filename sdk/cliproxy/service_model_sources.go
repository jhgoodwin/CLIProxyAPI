package cliproxy

import (
	"context"
	"net/http"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogsync"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelsource"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/proxyutil"
)

func (s *Service) synchronizeSourceModels(ctx context.Context, cfg *internalconfig.Config, a *coreauth.Auth, provider string, models []*ModelInfo) []*ModelInfo {
	if s == nil || cfg == nil || a == nil || s.coreManager == nil || (ctx != nil && ctx.Err() != nil) {
		return models
	}
	route, selected, ok := modelSourceRoute(cfg, a, provider)
	life := s.antigravityContext
	var snapshot *modelcatalogsync.Snapshot
	s.coreManager.PublishModelSourceIfCurrent(a, func() bool {
		s.modelSourcesMu.Lock()
		defer s.modelSourcesMu.Unlock()
		s.cfgMu.RLock()
		defer s.cfgMu.RUnlock()
		if s.cfg != cfg {
			return false
		}
		if !ok || life == nil {
			if s.modelSources != nil {
				s.modelSources.Remove(a.ID)
			}
			return true
		}
		if s.modelSources == nil {
			s.modelSources = modelcatalogsync.New()
		}
		transport, _, err := proxyutil.BuildHTTPTransport(route.TransportIdentity)
		if err != nil {
			s.modelSources.Remove(a.ID)
			return false
		}
		route.Client = &http.Client{}
		if transport != nil {
			route.Client.Transport = transport
		}
		snapshot = s.modelSources.Ensure(life, route, func() {
			if life.Err() != nil {
				return
			}
			current, exists := s.coreManager.GetByID(a.ID)
			if !exists || current.Disabled {
				return
			}
			s.refreshModelRegistrationForAuthWithContext(life, current, nil)
		})
		return true
	})
	if snapshot == nil {
		return models
	}
	return mergeSourceSnapshot(models, snapshot, selected)
}

func mergeSourceSnapshot(models []*ModelInfo, snapshot *modelcatalogsync.Snapshot, source internalconfig.ModelSource) []*ModelInfo {
	available := make(map[string]modelsource.Model, len(snapshot.Models))
	for _, m := range snapshot.Models {
		if !m.Available.Known || m.Available.Value {
			available[m.ID] = m
		}
	}
	out := make([]*ModelInfo, 0, len(models)+len(available))
	mapped := make(map[string]bool)
	// Runtime alias pools still include every configured canonical target. When
	// one pool member disappears but another remains, retain the missing member
	// as unknown evidence so discovery cannot promise the survivor's capabilities
	// for a request that execution can still route to the missing target.
	liveAliases := make(map[string]bool)
	for _, model := range models {
		if model != nil {
			id := model.MetadataModelID
			if id == "" {
				id = model.ID
			}
			if _, ok := available[id]; ok {
				liveAliases[model.ID] = true
			}
		}
	}
	for _, model := range models {
		if model == nil {
			continue
		}
		id := model.MetadataModelID
		if id == "" {
			id = model.ID
		}
		fact, exists := available[id]
		// Successful authoritative inventory removes unavailable routes; a failed fetch
		// never reaches here without its preserved last-good snapshot.
		if !exists {
			if liveAliases[model.ID] {
				clone := cloneModelInfoForCatalogRoute(model)
				clone.DiscoveryMetadata = &registry.DiscoveryMetadata{Capabilities: &registry.DiscoveryCapabilities{}}
				out = append(out, &clone)
			}
			continue
		}
		clone := cloneModelInfoForCatalogRoute(model)
		clone.DiscoveryMetadata = sourceDiscovery(fact, snapshot)
		applyDiscoveryOverrides(&clone, model)
		out = append(out, &clone)
		mapped[id] = true
	}
	if source.Inventory {
		for _, fact := range snapshot.Models {
			if mapped[fact.ID] || (fact.Available.Known && !fact.Available.Value) {
				continue
			}
			info := &ModelInfo{ID: fact.ID, MetadataModelID: fact.ID, Object: "model", OwnedBy: source.Provider, Type: "openai-compatibility", DisplayName: fact.ID, DiscoveryMetadata: sourceDiscovery(fact, snapshot)}
			if source.Kind == "anthropic" {
				info.Type = "claude"
			}
			if fact.Name.Known {
				info.DisplayName = fact.Name.Value
			}
			out = append(out, info)
		}
	}
	return out
}

func sourceDiscovery(model modelsource.Model, snapshot *modelcatalogsync.Snapshot) *registry.DiscoveryMetadata {
	c := model.Capabilities
	d := &registry.DiscoveryMetadata{Capabilities: &registry.DiscoveryCapabilities{}, Provenance: make(map[string]registry.FieldProvenance)}
	target := d.Capabilities
	mark := func(field string) {
		d.Provenance[field] = registry.FieldProvenance{Source: "provider-api", FetchedAt: snapshot.FetchedAt, SourceRevision: snapshot.Revision, Stale: snapshot.Stale}
	}
	if c.Operations.Known {
		target.Operations = []string{}
		for _, endpoint := range c.Operations.Value {
			// Only CPA-executable chat surfaces are advertised. Other operations require
			// dedicated configured executors; upstream advertising never creates them.
			switch endpoint {
			case "/api/v1/chat/completions", "/v1/messages":
				if !containsOperation(target.Operations, "chat") {
					target.Operations = append(target.Operations, "chat")
				}
			}
		}
		mark("operations")
	}
	if c.ContextLength.Known {
		target.ContextWindow = int(c.ContextLength.Value)
		mark("context_window")
	}
	if c.MaxInputTokens.Known {
		target.InputTokenLimit = int(c.MaxInputTokens.Value)
		mark("input_token_limit")
	}
	if c.MaxOutputTokens.Known {
		target.MaxOutputTokens = int(c.MaxOutputTokens.Value)
		mark("max_output_tokens")
	}
	if c.InputModalities.Known {
		target.InputModalities = append([]string{}, c.InputModalities.Value...)
		mark("input_modalities")
	}
	if c.OutputModalities.Known {
		target.OutputModalities = append([]string{}, c.OutputModalities.Value...)
		mark("output_modalities")
	}
	if c.SupportedParameters.Known {
		target.SupportedParameters = append([]string{}, c.SupportedParameters.Value...)
		mark("supported_parameters")
	}
	if c.Reasoning.Efforts.Known {
		target.SupportedReasoningLevels = append([]string{}, c.Reasoning.Efforts.Value...)
		mark("supported_reasoning_levels")
	}
	if c.Reasoning.Supported.Known {
		target.Reasoning = &registry.DiscoveryReasoning{Supported: c.Reasoning.Supported.Value}
		if c.Reasoning.CanDisable.Known {
			v := c.Reasoning.CanDisable.Value
			target.Reasoning.CanDisable = &v
		}
		if c.Reasoning.Efforts.Known {
			target.Reasoning.EffortLevels = append([]string{}, c.Reasoning.Efforts.Value...)
		}
		mark("reasoning")
	}
	return d
}
func containsOperation(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

func applyDiscoveryOverrides(target, configured *ModelInfo) {
	d := target.DiscoveryMetadata
	c := d.Capabilities
	mark := func(field string) { d.Provenance[field] = registry.FieldProvenance{Source: "administrator"} }
	if configured.MaxContextLength > 0 {
		c.ContextWindow = configured.MaxContextLength
		mark("context_window")
	}
	if configured.ExplicitOperations {
		c.Operations = append([]string{}, configured.Operations...)
		mark("operations")
	}
	if configured.ExplicitInputModalities {
		c.InputModalities = append([]string{}, configured.SupportedInputModalities...)
		mark("input_modalities")
	}
	if configured.ExplicitOutputModalities {
		c.OutputModalities = append([]string{}, configured.SupportedOutputModalities...)
		mark("output_modalities")
	}
	if configured.ExplicitThinking {
		c.Reasoning = registry.DiscoveryCapabilitiesForModel(&ModelInfo{Thinking: configured.Thinking}).Reasoning
		c.SupportedReasoningLevels = nil // Explicit administrator thinking replaces source effort evidence.
		mark("reasoning")
	}
}
