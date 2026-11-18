package openai

import (
	"net/http/httptest"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogconfig"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

func TestOpenAIModelsSharedOverrideUnknownInventoryAndFlag(t *testing.T) {
	r := registry.GetGlobalRegistry()
	r.RegisterClient("pf-override-handler", "compat", []*registry.ModelInfo{{ID: "groq/exact", Created: 123}})
	defer r.UnregisterClient("pf-override-handler")
	parsed, err := modelcatalogconfig.Parse([]byte("capabilities:\n  groq/exact:\n    context_window: 131072\n  absent:\n    context_window: 10\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.SDKConfig{ModelCatalogOverrides: &parsed}
	h := NewOpenAIAPIHandler(handlers.NewBaseAPIHandlers(cfg, nil))
	request := func() map[string]any {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/v1/models", nil)
		h.OpenAIModels(c)
		var result struct{ Data []map[string]any }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Data) != 1 {
			t.Fatal("override invented inventory")
		}
		return result.Data[0]
	}
	if _, ok := request()["context_window"]; ok {
		t.Fatal("off gate ignored")
	}
	cfg.Client.ModelListCapabilities = true
	if request()["context_window"] != float64(131072) {
		t.Fatal("unknown source not backfilled")
	}
	cfg.ModelCatalogOverrides = nil
	if _, ok := request()["context_window"]; ok {
		t.Fatal("removed override retained")
	}
}
