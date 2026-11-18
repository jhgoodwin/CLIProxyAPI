//go:build linux && cgo

package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestCapabilityConfigAndResponse(t *testing.T) {
	t.Cleanup(func() {
		if err := configureCatalog(nil); err != nil {
			t.Error(err)
		}
	})
	config := `enabled: true
operations:
  deepseek/deepseek-flash: [chat]
capabilities:
  deepseek/deepseek-flash:
    context_window: 1048576
    max_output_tokens: 393216
    input_modalities: [text, image]
    output_modalities: [text]
    supported_parameters: [temperature]
    reasoning:
      supported: true
      effort_levels: [low, high, max]
  deepseek/deepseek-v4-pro:
    context_window: 1048576
    input_modalities: []
    output_modalities: []
    reasoning:
      supported: true
      token_budget: {min: 0, max: 32768, dynamic_allowed: true}
  absent/model:
    context_window: 1
`
	raw, err := json.Marshal(map[string]any{"schema_version": 7, "config_yaml": []byte(config)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handleMethod(pluginabi.MethodPluginRegister, raw, nil); err != nil {
		t.Fatal(err)
	}
	hostCatalog := `{"schema_version":1,"object":"list","data":[{"id":"deepseek/deepseek-flash","object":"model","capabilities":{"context_window":1,"input_modalities":["text"],"reasoning":{"supported":true,"can_disable":true,"effort_levels":["low"],"token_budget":{"min":1,"max":100,"dynamic_allowed":false}}},"provenance":{"context_window":{"source":"provider-api"}},"coverage":{"route_count":1,"known_fields":["context_window"],"unknown_fields":["max_output_tokens","reasoning","operations"]}},{"id":"deepseek/deepseek-v4-pro","object":"model","capabilities":{}},{"id":"from-registry","object":"model","capabilities":{"context_window":1000}},{"id":"preserved","object":"model","capabilities":{}}]}`
	result, err := handleMethod(pluginabi.MethodNativeHandle, []byte(`{"Method":"GET","Path":"/v1/model-capabilities"}`), func(string, []byte) ([]byte, error) {
		return []byte(hostCatalog), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var response pluginapi.NativeResponse
	decodeResult(t, result, &response)
	var catalog pluginapi.ModelCatalogResponse
	if err := json.Unmarshal(response.Body, &catalog); err != nil {
		t.Fatal(err)
	}
	if len(catalog.Data) != 4 {
		t.Fatalf("config created models: %+v", catalog.Data)
	}
	flash := catalog.Data[0]
	if flash.Capabilities.ContextWindow != 1048576 || flash.Capabilities.MaxOutputTokens != 393216 ||
		!reflect.DeepEqual(flash.Capabilities.InputModalities, []string{"text", "image"}) ||
		!reflect.DeepEqual(flash.Capabilities.OutputModalities, []string{"text"}) ||
		!reflect.DeepEqual(flash.Capabilities.SupportedParameters, []string{"temperature"}) ||
		!reflect.DeepEqual(flash.Capabilities.Operations, []string{"chat"}) {
		t.Fatalf("overrides not applied: %+v", flash.Capabilities)
	}
	if flash.Capabilities.Reasoning == nil || !flash.Capabilities.Reasoning.Supported ||
		flash.Capabilities.Reasoning.CanDisable == nil || !*flash.Capabilities.Reasoning.CanDisable ||
		!reflect.DeepEqual(flash.Capabilities.Reasoning.EffortLevels, []string{"low", "high", "max"}) ||
		flash.Capabilities.Reasoning.TokenBudget == nil || flash.Capabilities.Reasoning.TokenBudget.Max != 100 {
		t.Fatalf("reasoning override/merge not applied: %+v", flash.Capabilities.Reasoning)
	}
	for _, field := range []string{"context_window", "max_output_tokens", "input_modalities", "output_modalities", "supported_parameters", "reasoning", "operations"} {
		if flash.Provenance[field].Source != "admin" {
			t.Errorf("provenance %s = %+v", field, flash.Provenance[field])
		}
	}
	for _, field := range []string{"max_output_tokens", "reasoning", "operations"} {
		if containsString(flash.Coverage.UnknownFields, field) {
			t.Errorf("coverage still unknown %s: %+v", field, flash.Coverage)
		}
	}
	for _, field := range []string{"context_window", "max_output_tokens", "input_modalities", "output_modalities", "supported_parameters", "reasoning", "operations"} {
		if !containsString(flash.Coverage.KnownFields, field) {
			t.Errorf("coverage missing known %s: %+v", field, flash.Coverage)
		}
	}
	pro := catalog.Data[1]
	if pro.Capabilities.ContextWindow != 1048576 || pro.Capabilities.InputModalities == nil || len(pro.Capabilities.InputModalities) != 0 ||
		pro.Capabilities.OutputModalities == nil || len(pro.Capabilities.OutputModalities) != 0 {
		t.Fatalf("empty explicit list lost: %+v", pro.Capabilities)
	}
	if pro.Capabilities.Reasoning == nil || pro.Capabilities.Reasoning.TokenBudget == nil ||
		pro.Capabilities.Reasoning.TokenBudget.Max != 32768 || !pro.Capabilities.Reasoning.TokenBudget.DynamicAllowed {
		t.Fatalf("token budget lost: %+v", pro.Capabilities.Reasoning)
	}
	if catalog.Data[2].Capabilities.ContextWindow != 1000 {
		t.Fatalf("unrelated model changed: %+v", catalog.Data[2])
	}
	// Reconfigure clears overrides, and an invalid replacement preserves the last good snapshot.
	if err := configureCatalog([]byte("capabilities:\n  preserved:\n    context_window: 123\n")); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		"capabilities:\n  x: {supported_parameters: []}\n",
		"capabilities:\n  x: {}\n",
		"capabilities:\n  '': {context_window: 1}\n",
		"capabilities:\n  x: {context_window: 0}\n",
		"capabilities:\n  x: {max_output_tokens: -1}\n",
		"capabilities:\n  x: {input_modalities: [text, text]}\n",
		"capabilities:\n  x: {input_modalities: ['']}\n",
		"capabilities:\n  x: {reasoning: {}}\n",
		"capabilities:\n  x: {reasoning: {supported: false, effort_levels: [low]}}\n",
		"capabilities:\n  x: {reasoning: {supported: true, effort_levels: []}}\n",
		"capabilities:\n  x: {reasoning: {supported: true, token_budget: {min: 10, max: 5}}}\n",
		"capabilities:\n  x: {unknown_field: 1}\n",
	} {
		if err := configureCatalog([]byte(invalid)); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
	overrideConfig.RLock()
	preserved := overrideConfig.value.capabilities["preserved"].ContextWindow
	overrideConfig.RUnlock()
	if preserved == nil || *preserved != 123 {
		t.Fatalf("invalid config replaced valid snapshot: %+v", preserved)
	}
	after, err := handleMethod(pluginabi.MethodNativeHandle, []byte(`{"Method":"GET","Path":"/v1/model-capabilities"}`), func(string, []byte) ([]byte, error) {
		return []byte(hostCatalog), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var afterResponse pluginapi.NativeResponse
	decodeResult(t, after, &afterResponse)
	var afterCatalog pluginapi.ModelCatalogResponse
	if err := json.Unmarshal(afterResponse.Body, &afterCatalog); err != nil {
		t.Fatal(err)
	}
	if afterCatalog.Data[3].Capabilities.ContextWindow != 123 {
		t.Fatalf("invalid config changed response: %+v", afterCatalog.Data[3].Capabilities)
	}
}

func TestReasoningSupportedFalse(t *testing.T) {
	t.Cleanup(func() {
		if err := configureCatalog(nil); err != nil {
			t.Error(err)
		}
	})
	config := `capabilities:
  model:
    reasoning:
      supported: false
`
	raw, err := json.Marshal(map[string]any{"schema_version": 7, "config_yaml": []byte(config)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handleMethod(pluginabi.MethodPluginRegister, raw, nil); err != nil {
		t.Fatal(err)
	}
	host := `{"schema_version":1,"object":"list","data":[{"id":"model","object":"model","capabilities":{"reasoning":{"supported":true,"can_disable":true,"effort_levels":["low"],"token_budget":{"min":1,"max":10,"dynamic_allowed":false}}}}]}`
	result, err := handleMethod(pluginabi.MethodNativeHandle, []byte(`{"Method":"GET","Path":"/v1/model-capabilities"}`), func(string, []byte) ([]byte, error) {
		return []byte(host), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var response pluginapi.NativeResponse
	decodeResult(t, result, &response)
	var catalog pluginapi.ModelCatalogResponse
	if err := json.Unmarshal(response.Body, &catalog); err != nil {
		t.Fatal(err)
	}
	reasoning := catalog.Data[0].Capabilities.Reasoning
	if reasoning == nil || reasoning.Supported || reasoning.CanDisable != nil || reasoning.EffortLevels != nil || reasoning.TokenBudget != nil {
		t.Fatalf("supported false did not clear reasoning: %+v", reasoning)
	}
}

func TestCanDisableFalseOverride(t *testing.T) {
	t.Cleanup(func() {
		if err := configureCatalog(nil); err != nil {
			t.Error(err)
		}
	})
	config := `capabilities:
  model:
    reasoning:
      supported: true
      can_disable: false
`
	raw, err := json.Marshal(map[string]any{"schema_version": 7, "config_yaml": []byte(config)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handleMethod(pluginabi.MethodPluginRegister, raw, nil); err != nil {
		t.Fatal(err)
	}
	host := `{"schema_version":1,"object":"list","data":[{"id":"model","object":"model","capabilities":{"reasoning":{"supported":true,"can_disable":true,"effort_levels":["low"]}}}]}`
	result, err := handleMethod(pluginabi.MethodNativeHandle, []byte(`{"Method":"GET","Path":"/v1/model-capabilities"}`), func(string, []byte) ([]byte, error) {
		return []byte(host), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var response pluginapi.NativeResponse
	decodeResult(t, result, &response)
	if !strings.Contains(string(response.Body), `"can_disable":false`) {
		t.Fatalf("explicit false missing from response: %s", response.Body)
	}
	var catalog pluginapi.ModelCatalogResponse
	if err := json.Unmarshal(response.Body, &catalog); err != nil {
		t.Fatal(err)
	}
	reasoning := catalog.Data[0].Capabilities.Reasoning
	if reasoning == nil || reasoning.CanDisable == nil || *reasoning.CanDisable {
		t.Fatalf("explicit false lost: %+v", reasoning)
	}
	if !reflect.DeepEqual(reasoning.EffortLevels, []string{"low"}) {
		t.Fatalf("omitted effort_levels did not preserve host value: %+v", reasoning)
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
