package modelconfig

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"testing"
)

func TestModelOperationsAffectRoutingHashes(t *testing.T) {
	hashes := []struct {
		name string
		hash func([]string) string
	}{
		{"claude", func(o []string) string {
			return ComputeClaudeModelsHash([]config.ClaudeModel{{Name: "model", Operations: o}})
		}},
		{"codex", func(o []string) string {
			return ComputeCodexModelsHash([]config.CodexModel{{Name: "model", Operations: o}})
		}},
		{"gemini", func(o []string) string {
			return ComputeGeminiModelsHash([]config.GeminiModel{{Name: "model", Operations: o}})
		}},
		{"vertex", func(o []string) string {
			return ComputeVertexCompatModelsHash([]config.VertexCompatModel{{Name: "model", Operations: o}})
		}},
		{"compatible", func(o []string) string {
			return ComputeOpenAICompatModelsHash([]config.OpenAICompatibilityModel{{Name: "model", Operations: o}})
		}},
	}
	for _, tc := range hashes {
		seen := map[string]bool{}
		for _, operations := range [][]string{nil, {}, {"chat"}, {"embedding"}, {"chat", "image-generation"}} {
			hash := tc.hash(operations)
			if seen[hash] {
				t.Errorf("%s operations change ignored: %v", tc.name, operations)
			}
			seen[hash] = true
		}
	}
}
