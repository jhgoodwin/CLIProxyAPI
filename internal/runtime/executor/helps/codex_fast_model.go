package helps

import (
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
)

func isCodexSolFastModel(model string) bool {
	switch model {
	case "gpt-6.1-sol-fast", "gpt-6.2-sol-fast":
		return true
	default:
		return false
	}
}

// CodexBaseModel resolves the selectable fast variant to its upstream model.
func CodexBaseModel(model string) string {
	base := thinking.ParseSuffix(model).ModelName
	if isCodexSolFastModel(base) {
		return strings.TrimSuffix(base, "-fast")
	}
	return base
}

// ApplyCodexFastModelTier selects priority before the final user payload rules.
func ApplyCodexFastModelTier(body []byte, model string) []byte {
	if isCodexSolFastModel(thinking.ParseSuffix(model).ModelName) {
		return SetStringIfDifferent(body, "service_tier", "priority")
	}
	return body
}

// ApplyCodexFastModelTierDoc selects priority before the final user payload rules.
func ApplyCodexFastModelTierDoc(doc *ojson.Doc, model string) {
	if isCodexSolFastModel(thinking.ParseSuffix(model).ModelName) {
		SetStringIfDifferentDoc(doc, "service_tier", "priority")
	}
}
