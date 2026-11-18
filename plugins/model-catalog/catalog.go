//go:build linux && cgo

package main

import (
	"fmt"
	"net/http"
	"sync"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogapply"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogconfig"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const catalogPath = "/v1/model-capabilities"

type hostCaller func(string, []byte) ([]byte, error)

type capabilityOverride = modelcatalogconfig.CapabilityOverride
type reasoningOverride = modelcatalogconfig.ReasoningOverride
type tokenBudgetOverride = modelcatalogconfig.TokenBudgetOverride
type catalogOverrides struct {
	operations   map[string][]string
	capabilities map[string]capabilityOverride
}

var overrideConfig struct {
	sync.RWMutex
	value catalogOverrides
}

func configureCatalog(raw []byte) error {
	config, err := modelcatalogconfig.Parse(raw)
	if err != nil {
		return err
	}
	overrideConfig.Lock()
	overrideConfig.value = catalogOverrides{operations: config.Operations, capabilities: config.Capabilities}
	overrideConfig.Unlock()
	return nil
}
func applyOverrides(models []pluginapi.CatalogModel) {
	overrideConfig.RLock()
	config := overrideConfig.value
	overrideConfig.RUnlock()
	modelcatalogapply.Apply(models, modelcatalogconfig.Config{Operations: config.operations, Capabilities: config.capabilities})
}
func validateOperations(v map[string][]string) error { return modelcatalogconfig.ValidateOperations(v) }
func validateCapabilityOverride(id string, v capabilityOverride) error {
	return modelcatalogconfig.ValidateCapabilityOverride(id, v)
}
func validateStringList(name string, v []string) error {
	return modelcatalogconfig.ValidateStringList(name, v)
}
func validateReasoningOverride(id string, v reasoningOverride) error {
	return modelcatalogconfig.ValidateReasoningOverride(id, v)
}
func applyReasoningOverride(c *pluginapi.CatalogCapabilities, v reasoningOverride) {
	modelcatalogapply.ApplyReasoningOverride(c, v)
}
func cloneReasoning(v *pluginapi.CatalogReasoning) *pluginapi.CatalogReasoning {
	return modelcatalogapply.CloneReasoning(v)
}
func markOverride(m *pluginapi.CatalogModel, field string) { modelcatalogapply.MarkOverride(m, field) }

func handleMethod(method string, raw []byte, host hostCaller) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		var request struct {
			SchemaVersion uint32 `json:"schema_version"`
			ConfigYAML    []byte `json:"config_yaml"`
		}
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
		if request.SchemaVersion < pluginabi.SchemaVersionNativeAPI {
			return nil, fmt.Errorf("model-catalog requires host schema version 7 or newer with host.models.list")
		}
		if err := configureCatalog(request.ConfigYAML); err != nil {
			return nil, err
		}
		return okEnvelope(map[string]any{
			"schema_version": pluginabi.SchemaVersion,
			"metadata":       pluginapi.Metadata{Name: "model-catalog", Version: "0.1.0", Author: "jhgoodwin", GitHubRepository: "https://github.com/jhgoodwin/CLIProxyAPI"},
			"capabilities":   map[string]bool{"native_api": true},
		})
	case pluginabi.MethodNativeRegister:
		return okEnvelope(map[string]any{"routes": []map[string]string{{"method": http.MethodGet, "path": catalogPath}}})
	case pluginabi.MethodNativeHandle:
		var request struct {
			pluginapi.NativeRequest
			HostCallbackID string `json:"host_callback_id,omitempty"`
		}
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
		if request.Path != catalogPath {
			return nativeError(http.StatusNotFound, "not_found", "Unknown catalog route")
		}
		if request.Method != http.MethodGet {
			return okEnvelope(pluginapi.NativeResponse{StatusCode: http.StatusMethodNotAllowed, Headers: http.Header{"Allow": {http.MethodGet}}})
		}
		// No query filters are supported. Never imply tenant/model filters were applied.
		if len(request.Query) != 0 || len(request.Body) != 0 {
			return nativeError(http.StatusBadRequest, "invalid_request", "Catalog accepts no query parameters or request body")
		}
		callback, err := json.Marshal(map[string]string{"host_callback_id": request.HostCallbackID})
		if err != nil {
			return nil, err
		}
		if host == nil {
			return nativeError(http.StatusServiceUnavailable, "catalog_unavailable", "Model catalog unavailable")
		}
		result, err := host(pluginabi.MethodHostModelsList, callback)
		if err != nil {
			return nativeError(http.StatusServiceUnavailable, "catalog_unavailable", "Model catalog unavailable")
		}
		var catalog pluginapi.ModelCatalogResponse
		if err := json.Unmarshal(result, &catalog); err != nil || catalog.SchemaVersion != 1 || catalog.Object != "list" || catalog.Data == nil {
			return nativeError(http.StatusServiceUnavailable, "catalog_unavailable", "Invalid model catalog response")
		}
		applyOverrides(catalog.Data)
		// Re-encode the allowlisted SDK DTO, not arbitrary callback fields.
		body, err := json.Marshal(catalog)
		if err != nil {
			return nil, err
		}
		return okEnvelope(pluginapi.NativeResponse{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}, Body: body})
	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		return okEnvelope(struct{}{})
	default:
		return nil, fmt.Errorf("unsupported plugin method %q", method)
	}
}

func nativeError(status int, code, message string) ([]byte, error) {
	body, err := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": message}})
	if err != nil {
		return nil, err
	}
	return okEnvelope(pluginapi.NativeResponse{StatusCode: status, Headers: http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}, Body: body})
}
