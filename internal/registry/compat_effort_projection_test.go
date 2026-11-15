package registry

import (
	"reflect"
	"testing"
)

func TestDirectEffortProjectionAllRoutes(t *testing.T) {
	direct := func(levels []string) *ModelInfo {
		return &ModelInfo{DiscoveryMetadata: &DiscoveryMetadata{Capabilities: &DiscoveryCapabilities{SupportedReasoningLevels: levels}}}
	}
	legacy := &ModelInfo{Thinking: &ThinkingSupport{Levels: []string{"high", "medium"}}}
	for _, tc := range []struct {
		name   string
		routes []*ModelInfo
		want   []string
	}{
		{"direct", []*ModelInfo{direct([]string{"low", "high"})}, []string{"low", "high"}},
		{"empty", []*ModelInfo{direct([]string{})}, []string{}},
		{"mixed", []*ModelInfo{direct([]string{"low", "high"}), legacy}, []string{"high"}},
		{"mixed-reversed", []*ModelInfo{legacy, direct([]string{"low", "high"})}, []string{"high"}},
		{"unknown", []*ModelInfo{direct([]string{"high"}), {}}, nil},
		{"empty-unknown", []*ModelInfo{direct([]string{}), {}}, nil},
		{"unknown-empty", []*ModelInfo{{}, direct([]string{})}, nil},
		{"synthetic", []*ModelInfo{direct([]string{"high"}), {SyntheticThinking: true, Thinking: &ThinkingSupport{Levels: []string{"high"}}}}, nil},
		{"empty-known", []*ModelInfo{direct([]string{}), legacy}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := GetGlobalRegistry()
			for i, m := range tc.routes {
				m.ID = "pf-direct-effort"
				client := tc.name + string(rune('a'+i))
				r.RegisterClient(client, "compat", []*ModelInfo{m})
				defer r.UnregisterClient(client)
			}
			got, known := r.GetOpenAIModelCapabilities()["pf-direct-effort"]["supported_reasoning_levels"]
			if tc.want == nil {
				if known {
					t.Fatalf("unknown became %#v", got)
				}
			} else if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v want %#v", got, tc.want)
			}
		})
	}
}
