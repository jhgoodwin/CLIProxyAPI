package pluginhost

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func catalogBoolPointer(v bool) *bool { return &v }

func readTestCatalog(t *testing.T) (pluginapi.ModelCatalogResponse, string) {
	t.Helper()
	var host Host
	raw, errCall := host.callFromPlugin(context.Background(), pluginabi.MethodHostModelsList, []byte(`{}`))
	if errCall != nil {
		t.Fatal(errCall)
	}
	var envelope pluginabi.Envelope
	if errDecode := json.Unmarshal(raw, &envelope); errDecode != nil {
		t.Fatal(errDecode)
	}
	if !envelope.OK {
		t.Fatalf("callback failed: %s", raw)
	}
	var catalog pluginapi.ModelCatalogResponse
	if errDecode := json.Unmarshal(envelope.Result, &catalog); errDecode != nil {
		t.Fatal(errDecode)
	}
	return catalog, string(envelope.Result)
}

func TestModelCatalogFieldsMappingOrderAndSafety(t *testing.T) {
	r := registry.GetGlobalRegistry()
	clientID := "catalog-fields-client"
	r.RegisterClient(clientID, "catalog-test", []*registry.ModelInfo{
		{ID: "catalog-z", ContextLength: 300, OutputTokenLimit: 20, Thinking: &registry.ThinkingSupport{Min: 0, Max: 100}},
		{
			ID: "catalog-a", Object: "model", OwnedBy: "owner", DisplayName: "A Model", Description: "description",
			ContextLength: 100, MaxContextLength: 200, InputTokenLimit: 90, OutputTokenLimit: 10, MaxCompletionTokens: 30,
			SupportedInputModalities: []string{" TEXT ", "IMAGE", "text", ""}, SupportedOutputModalities: []string{"TEXT"},
			SupportedParameters: []string{"temperature", "reasoning_effort"}, Thinking: &registry.ThinkingSupport{Levels: []string{"none", "high"}},
			MetadataModelID: "private-canonical-id", Config: &registry.ModelConfig{OverrideHeader: map[string]string{"Authorization": "secret-header-value"}},
			NativeCapabilities: &registry.NativeCapabilities{}, SupportConfigurationUpdate: true, SupportsWebSearch: true,
		},
	})
	t.Cleanup(func() { r.UnregisterClient(clientID) })
	catalog, raw := readTestCatalog(t)
	if catalog.SchemaVersion != 1 || catalog.Object != "list" || catalog.Data == nil {
		t.Fatalf("unexpected catalog envelope: %#v", catalog)
	}
	var a, z *pluginapi.CatalogModel
	for i := range catalog.Data {
		if i > 0 && catalog.Data[i-1].ID >= catalog.Data[i].ID {
			t.Fatalf("models not sorted: %#v", catalog.Data)
		}
		switch catalog.Data[i].ID {
		case "catalog-a":
			a = &catalog.Data[i]
		case "catalog-z":
			z = &catalog.Data[i]
		}
	}
	if a == nil || z == nil {
		t.Fatal("registered models absent")
	}
	if a.ID != "catalog-a" || a.Object != "model" || a.OwnedBy != "owner" || a.DisplayName != "A Model" || a.Description != "description" {
		t.Fatalf("identity mapping: %#v", a)
	}
	want := pluginapi.CatalogCapabilities{
		ContextWindow: 200, MaxOutputTokens: 30, InputTokenLimit: 90,
		InputModalities: []string{"text", "image"}, OutputModalities: []string{"text"}, SupportedParameters: []string{"temperature", "reasoning_effort"},
		Reasoning: &pluginapi.CatalogReasoning{Supported: true, CanDisable: catalogBoolPointer(true), EffortLevels: []string{"none", "high"}},
	}
	if !reflect.DeepEqual(a.Capabilities, want) {
		t.Fatalf("capabilities = %#v, want %#v", a.Capabilities, want)
	}
	if z.Capabilities.ContextWindow != 300 || z.Capabilities.MaxOutputTokens != 20 || z.Capabilities.Reasoning.TokenBudget == nil || z.Capabilities.Reasoning.TokenBudget.Max != 100 {
		t.Fatalf("fallback/budget mapping: %#v", z)
	}
	for _, forbidden := range []string{"private-canonical-id", "secret-header-value", "Authorization", "config", "override_header", "metadata_model", "native_capabilities", "web_search", "tool_search", "auth", "supported_operations", "supported_tools"} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("catalog exposed %q: %s", forbidden, raw)
		}
	}
}

func TestModelCatalogUnknownVersusFalse(t *testing.T) {
	models := []struct {
		name string
		info registry.ModelInfo
		want string
	}{
		{"unknown", registry.ModelInfo{ID: "unknown", ContextLength: -1, MaxCompletionTokens: -1}, `{"id":"unknown","object":"model","capabilities":{}}`},
		{"known false", registry.ModelInfo{ID: "reasoning", Thinking: &registry.ThinkingSupport{Max: 10}}, `{"id":"reasoning","object":"model","capabilities":{"reasoning":{"supported":true,"can_disable":false,"token_budget":{"min":0,"max":10,"dynamic_allowed":false}}}}`},
		{"dynamic without bounds", registry.ModelInfo{ID: "dynamic", Thinking: &registry.ThinkingSupport{DynamicAllowed: true, ZeroAllowed: true}}, `{"id":"dynamic","object":"model","capabilities":{"reasoning":{"supported":true,"can_disable":true}}}`},
		{"adaptive levels", registry.ModelInfo{ID: "claude-opus-4-7", Thinking: &registry.ThinkingSupport{DynamicAllowed: true, ZeroAllowed: true, Levels: []string{"low", "medium", "high", "xhigh", "max"}}}, `{"id":"claude-opus-4-7","object":"model","capabilities":{"reasoning":{"supported":true,"can_disable":true,"effort_levels":["low","medium","high","xhigh","max"]}}}`},
		{"auto level", registry.ModelInfo{ID: "auto", Thinking: &registry.ThinkingSupport{DynamicAllowed: true, Levels: []string{"auto", "high"}}}, `{"id":"auto","object":"model","capabilities":{"reasoning":{"supported":true,"can_disable":false,"effort_levels":["auto","high"]}}}`},
		{"dynamic budget", registry.ModelInfo{ID: "budget", Thinking: &registry.ThinkingSupport{Max: 32768, DynamicAllowed: true}}, `{"id":"budget","object":"model","capabilities":{"reasoning":{"supported":true,"can_disable":false,"token_budget":{"min":0,"max":32768,"dynamic_allowed":true}}}}`},
	}
	for _, tc := range models {
		t.Run(tc.name, func(t *testing.T) {
			raw, errMarshal := json.Marshal(catalogModelFromInfo(&tc.info))
			if errMarshal != nil || string(raw) != tc.want {
				t.Fatalf("got %s (%v), want %s", raw, errMarshal, tc.want)
			}
		})
	}
}

func TestModelCatalogLiveAvailability(t *testing.T) {
	r := registry.GetGlobalRegistry()
	const clientID, modelID = "catalog-live-client", "catalog-live-model"
	t.Cleanup(func() { r.UnregisterClient(clientID) })
	assertPresent := func(want bool) {
		t.Helper()
		catalog, _ := readTestCatalog(t)
		present := false
		for _, model := range catalog.Data {
			present = present || model.ID == modelID
		}
		if present != want {
			t.Fatalf("live presence = %v, want %v", present, want)
		}
	}
	assertPresent(false)
	r.RegisterClient(clientID, "catalog-test", []*registry.ModelInfo{{ID: modelID}})
	assertPresent(true)
	r.SuspendClientModel(clientID, modelID, "manual")
	assertPresent(false)
	r.ResumeClientModel(clientID, modelID)
	assertPresent(true)
	r.SetModelQuotaExceeded(clientID, modelID)
	assertPresent(true) // Registry preserves listing during recoverable quota cooldowns.
	r.UnregisterClient(clientID)
	assertPresent(false)
}

func TestModelCatalogExplicitOperationsAndIsolation(t *testing.T) {
	r := registry.GetGlobalRegistry()
	const clientID = "catalog-explicit-operations"
	models := []*registry.ModelInfo{
		{ID: "catalog-new-arbitrary-id", Operations: []string{"chat", "image-generation"}},
		{ID: "catalog-embedding", Operations: []string{"embedding"}},
		{ID: "catalog-video", Operations: []string{"video-generation"}},
		{ID: "catalog-audio", Operations: []string{"speech-generation", "transcription"}},
		{ID: "catalog-classifier", Operations: []string{"classification"}},
		{ID: "gpt-image-catalog-unknown", Type: "openai", OwnedBy: "openai", SupportedGenerationMethods: []string{"generateContent"}, SupportedOutputModalities: []string{"IMAGE"}},
	}
	r.RegisterClient(clientID, "catalog-test", models)
	t.Cleanup(func() { r.UnregisterClient(clientID) })
	catalog, _ := readTestCatalog(t)
	for _, want := range models {
		found := false
		for _, got := range catalog.Data {
			if got.ID != want.ID {
				continue
			}
			found = true
			if !reflect.DeepEqual(got.Capabilities.Operations, want.Operations) {
				t.Errorf("%s operations = %v, want %v", got.ID, got.Capabilities.Operations, want.Operations)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var encoded struct {
				Capabilities map[string]json.RawMessage `json:"capabilities"`
			}
			if err := json.Unmarshal(raw, &encoded); err != nil {
				t.Fatal(err)
			}
			if _, present := encoded.Capabilities["operations"]; want.Operations == nil && present {
				t.Errorf("guessed operations from name/provider/method/modalities: %s", raw)
			}
		}
		if !found {
			t.Errorf("missing %s", want.ID)
		}
	}
	projected := catalogModelFromInfo(models[0])
	projected.Capabilities.Operations[0] = "mutated"
	if models[0].Operations[0] != "chat" {
		t.Fatal("catalog projection shares operations")
	}
}

func TestModelOperationsAdapterRoundTripAndCloning(t *testing.T) {
	original := pluginapi.ModelInfo{ID: "new-arbitrary-id", Operations: []string{"chat", "image-generation"}}
	registered := pluginModelInfoToRegistryModelInfo(original)
	if !reflect.DeepEqual(registered.Operations, original.Operations) {
		t.Fatalf("plugin-to-registry conversion lost operations: %v", registered.Operations)
	}
	original.Operations[0] = "mutated-plugin"
	if registered.Operations[0] != "chat" {
		t.Fatal("plugin-to-registry conversion shares operations")
	}
	exported := registryModelInfoToPluginModelInfo(registered)
	cloned := cloneRegistryModels([]*registry.ModelInfo{registered})[0]
	if !reflect.DeepEqual(exported.Operations, registered.Operations) || !reflect.DeepEqual(cloned.Operations, registered.Operations) {
		t.Fatal("registry conversion/clone lost operations")
	}
	exported.Operations[0] = "mutated-export"
	cloned.Operations[0] = "mutated-clone"
	if registered.Operations[0] != "chat" {
		t.Fatal("registry conversion/clone shares operations")
	}
	raw, err := json.Marshal(exported)
	if err != nil || !strings.Contains(string(raw), `"operations":[`) {
		t.Fatalf("plugin ModelInfo wire operations missing: %s (%v)", raw, err)
	}
	var decoded pluginapi.ModelInfo
	if err := json.Unmarshal(raw, &decoded); err != nil || !reflect.DeepEqual(decoded.Operations, exported.Operations) {
		t.Fatalf("plugin ModelInfo wire round trip lost operations: %v (%v)", decoded.Operations, err)
	}
}

func TestModelCatalogMalformedRequests(t *testing.T) {
	var host Host
	for _, request := range []string{"", "{", "null", "[]", "true", `{} {}`, `{"options":{"provider":"x"}}`, `{"provider":"x"}`, `{"options":[]}`, `{"options":null}`, `{"host_callback_id":42}`, `{"host_callback_id":null}`} {
		t.Run(request, func(t *testing.T) {
			if _, errCall := host.callFromPlugin(context.Background(), pluginabi.MethodHostModelsList, []byte(request)); errCall == nil {
				t.Fatalf("accepted invalid request %q", request)
			}
		})
	}
	for _, request := range []string{`{}`, `{"options":{}}`, `{"host_callback_id":"callback"}`} {
		if _, errCall := host.callFromPlugin(context.Background(), pluginabi.MethodHostModelsList, []byte(request)); errCall != nil {
			t.Errorf("rejected valid request %q: %v", request, errCall)
		}
	}
}
