//go:build linux && cgo

package pluginhost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Exercise the real shared-library ABI, callback envelope, route registration,
// and native response framing rather than only testing the two ends separately.
func TestModelCatalogNativeSharedLibrary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-catalog.so")
	cmd := exec.Command("go", "build", "-p=2", "-buildmode=c-shared", "-o", path, "../../plugins/model-catalog")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build catalog plugin: %v\n%s", err, output)
	}
	host := New()
	file := pluginFile{ID: "model-catalog", Path: path, Version: "test"}
	client, err := (dynamicLibraryLoader{}).Open(file, host)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Shutdown()
	plugin, err := registerRPCPlugin(context.Background(), host, file.ID, client, pluginabi.MethodPluginRegister, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plugin.Capabilities.NativeAPI == nil {
		t.Fatal("catalog did not register NativeAPI")
	}
	// Preserve the callback-owning host while installing the registered capability.
	setHostSnapshotForTest(host, true, capabilityRecord{id: file.ID, path: path, version: file.Version, plugin: plugin})
	host.RegisterNativeRoutes(context.Background(), nil)
	if !host.HasNativeRoute("/v1/model-capabilities") {
		t.Fatal("catalog route unavailable")
	}
	if host.HasNativeRoute("/v1/models") {
		t.Fatal("catalog replaced built-in discovery")
	}
	reg := registry.GetGlobalRegistry()
	const clientID = "model-catalog-native-test"
	const modelID = "catalog-native-test-model"
	reg.RegisterClient(clientID, "test", []*registry.ModelInfo{{ID: modelID, Operations: []string{"chat", "image-generation"}, ContextLength: 123456, MaxCompletionTokens: 8192, SupportedInputModalities: []string{"TEXT", "IMAGE"}, Thinking: &registry.ThinkingSupport{Levels: []string{"low", "high"}}, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"Authorization": "SECRET"}}}})
	defer reg.UnregisterClient(clientID)
	recorder := httptest.NewRecorder()
	if !host.ServeNativeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/model-capabilities", nil)) {
		t.Fatal("catalog route not handled")
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("catalog status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "SECRET") {
		t.Fatal("upstream header leaked")
	}
	var catalog pluginapi.ModelCatalogResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	for _, model := range catalog.Data {
		if model.ID == modelID {
			if model.Capabilities.ContextWindow != 123456 || model.Capabilities.MaxOutputTokens != 8192 || model.Capabilities.Reasoning == nil {
				t.Fatalf("lost capabilities: %+v", model)
			}
			if len(model.Capabilities.Operations) != 2 || model.Capabilities.Operations[0] != "chat" || model.Capabilities.Operations[1] != "image-generation" {
				t.Fatalf("lost explicit operations over native ABI: %+v", model)
			}
			return
		}
	}
	t.Fatal("registered model missing from catalog")
}
