package openai

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

func TestOpenAIModelsCapabilityOptIn(t *testing.T) {
	r := registry.GetGlobalRegistry()
	r.RegisterClient("pf-handler-test", "openai-compatibility", []*registry.ModelInfo{{ID: "pf-deepseek", Created: 123, OwnedBy: "deepseek", Type: "private-type", Version: "private-version", DisplayName: "private-display", MetadataModelID: "private-route", SupportedInputModalities: []string{"text"}, SyntheticThinking: true, Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}}})
	t.Cleanup(func() { r.UnregisterClient("pf-handler-test") })
	cfg := &config.SDKConfig{}
	h := NewOpenAIAPIHandler(handlers.NewBaseAPIHandlers(cfg, nil))
	request := func(url string) []byte {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", url, nil)
		h.OpenAIModels(c)
		if w.Code != 200 {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	off := request("/v1/models")
	// Fixed creation time makes the legacy byte contract exact and reproducible.
	want := []byte(`{"data":[{"created":123,"id":"pf-deepseek","object":"model","owned_by":"deepseek"}],"object":"list"}`)
	if !bytes.Equal(off, want) {
		t.Fatalf("off bytes %s, want %s", off, want)
	}
	codexOff := request("/v1/models?client_version=0.149.1")
	cfg.Client.ModelListCapabilities = true
	on := request("/v1/models")
	var response struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(on, &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Data) != 1 || len(response.Data[0]) != 5 {
		t.Fatalf("unexpected on response: %s", on)
	}
	if got, _ := json.Marshal(response.Data[0]["input_modalities"]); string(got) != `["text"]` {
		t.Fatalf("modalities %s", got)
	}
	for _, secret := range []string{"private-", "supported_reasoning_levels", "context_window", "max_output_tokens", "null"} {
		if strings.Contains(string(on), secret) {
			t.Fatalf("unexpected %q in %s", secret, on)
		}
	}
	if codexOn := request("/v1/models?client_version=0.149.1"); !bytes.Equal(codexOff, codexOn) {
		t.Fatal("flag changed Codex compact response")
	}
	cfg.Client.ModelListCapabilities = false
	if again := request("/v1/models"); !bytes.Equal(off, again) {
		t.Fatalf("off bytes changed: %s", again)
	}
}
