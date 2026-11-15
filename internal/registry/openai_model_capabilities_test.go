package registry

import (
	"reflect"
	"testing"
)

func TestOpenAIModelCapabilitiesConservative(t *testing.T) {
	for _, tc := range []struct {
		name   string
		routes []*ModelInfo
		want   map[string]any
	}{
		{"legacy facts", []*ModelInfo{{SupportedInputModalities: []string{"text"}, SupportedOutputModalities: []string{"text"}, ContextLength: 100, MaxContextLength: 80, MaxCompletionTokens: 20, SupportedParameters: []string{"temperature"}, Thinking: &ThinkingSupport{Levels: []string{"low", "high"}}}}, map[string]any{"input_modalities": []string{"text"}, "output_modalities": []string{"text"}, "context_window": 80, "max_output_tokens": 20, "supported_parameters": []string{"temperature"}, "supported_reasoning_levels": []string{"low", "high"}}},
		{"unknown and synthetic", []*ModelInfo{{OutputTokenLimit: 999, SyntheticThinking: true, Thinking: &ThinkingSupport{Levels: []string{"low", "medium", "high"}}}}, map[string]any{}},
		{"intersection", []*ModelInfo{{DiscoveryMetadata: &DiscoveryMetadata{Capabilities: &DiscoveryCapabilities{ContextWindow: 100, MaxOutputTokens: 30, InputModalities: []string{"text", "image"}, SupportedParameters: []string{"temperature", "top_p"}, Reasoning: &DiscoveryReasoning{Supported: true, EffortLevels: []string{"low", "high"}}}}}, {DiscoveryMetadata: &DiscoveryMetadata{Capabilities: &DiscoveryCapabilities{ContextWindow: 80, MaxOutputTokens: 20, InputModalities: []string{"text"}, SupportedParameters: []string{"top_p"}, Reasoning: &DiscoveryReasoning{Supported: true, EffortLevels: []string{"high"}}}}}}, map[string]any{"context_window": 80, "max_output_tokens": 20, "input_modalities": []string{"text"}, "supported_parameters": []string{"top_p"}, "supported_reasoning_levels": []string{"high"}}},
		{"authoritative unknown", []*ModelInfo{{ContextLength: 100, MaxCompletionTokens: 50, SupportedInputModalities: []string{"text"}, Thinking: &ThinkingSupport{Levels: []string{"high"}}, DiscoveryMetadata: &DiscoveryMetadata{Capabilities: &DiscoveryCapabilities{}}}}, map[string]any{}},
		{"one unknown route", []*ModelInfo{{ContextLength: 100, SupportedInputModalities: []string{"text"}}, {}}, map[string]any{}},
		{"known false", []*ModelInfo{{DiscoveryMetadata: &DiscoveryMetadata{Capabilities: &DiscoveryCapabilities{InputModalities: []string{}, OutputModalities: []string{}, SupportedParameters: []string{}, Reasoning: &DiscoveryReasoning{Supported: false}}}}}, map[string]any{"input_modalities": []string{}, "output_modalities": []string{}, "supported_parameters": []string{}, "supported_reasoning_levels": []string{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := GetGlobalRegistry()
			for i, route := range tc.routes {
				client := tc.name + string(rune('a'+i))
				route.ID = "pf-capabilities-test"
				route.MetadataModelID = "private-route-secret"
				r.RegisterClient(client, "openai-compatibility", []*ModelInfo{route})
				t.Cleanup(func() { r.UnregisterClient(client) })
			}
			got := r.GetOpenAIModelCapabilities()["pf-capabilities-test"]
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}
