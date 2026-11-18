//go:build linux && cgo

package main

import (
	"reflect"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestOperationsConfigAndResponse(t *testing.T) {
	t.Cleanup(func() {
		if err := configureCatalog(nil); err != nil {
			t.Error(err)
		}
	})
	raw, err := json.Marshal(map[string]any{"schema_version": 7, "config_yaml": []byte("enabled: true\noperations:\n  private/new-chat: [chat]\n  mixed: [chat, image-generation]\n  absent-op: [chat]\n")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handleMethod(pluginabi.MethodPluginRegister, raw, nil); err != nil {
		t.Fatal(err)
	}
	result, err := handleMethod(pluginabi.MethodNativeHandle, []byte(`{"Method":"GET","Path":"/v1/model-capabilities"}`), func(string, []byte) ([]byte, error) {
		return []byte(`{"schema_version":1,"object":"list","data":[{"id":"private/new-chat","object":"model","capabilities":{}},{"id":"mixed","object":"model","capabilities":{"operations":["embedding"]}},{"id":"from-registry","object":"model","capabilities":{"operations":["image-generation"]}}]}`), nil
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
	for i, want := range [][]string{{"chat"}, {"chat", "image-generation"}, {"image-generation"}} {
		if !reflect.DeepEqual(catalog.Data[i].Capabilities.Operations, want) {
			t.Fatalf("operations=%v want=%v", catalog.Data[i].Capabilities.Operations, want)
		}
	}
	// A config-only ID must not create an available model.
	if len(catalog.Data) != 3 {
		t.Fatalf("config created models: %+v", catalog.Data)
	}
	// Reconfigure clears old config; invalid replacement must preserve last-good state.
	if err := configureCatalog([]byte("operations:\n  preserved: [chat]\n")); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"operations:\n  x: []\n", "operations:\n  x: [guessed]\n", "operations:\n  x: [chat, chat]\n", "operations:\n  '': [chat]\n", "unknown: true\n"} {
		if err := configureCatalog([]byte(invalid)); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
	overrideConfig.RLock()
	got := append([]string(nil), overrideConfig.value.operations["preserved"]...)
	overrideConfig.RUnlock()
	if !reflect.DeepEqual(got, []string{"chat"}) {
		t.Fatalf("invalid config replaced valid snapshot: %v", got)
	}
}
