//go:build linux && cgo

package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func decodeResult(t *testing.T, raw []byte, target any) {
	t.Helper()
	var envelope pluginabi.Envelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	if !envelope.OK {
		t.Fatalf("unsuccessful envelope: %s", raw)
	}
	if err := json.Unmarshal(envelope.Result, target); err != nil {
		t.Fatal(err)
	}
}

func TestRegistration(t *testing.T) {
	for _, method := range []string{pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure} {
		raw, err := handleMethod(method, []byte(`{"schema_version":7}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Capabilities map[string]bool `json:"capabilities"`
		}
		decodeResult(t, raw, &result)
		if len(result.Capabilities) != 1 || !result.Capabilities["native_api"] {
			t.Fatalf("unexpected capabilities: %+v", result)
		}
	}
	if _, err := handleMethod(pluginabi.MethodPluginRegister, []byte(`{"schema_version":6}`), nil); err == nil {
		t.Fatal("accepted unsupported host")
	}
	raw, err := handleMethod(pluginabi.MethodNativeRegister, []byte(`{}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Routes []struct{ Method, Path string }
	}
	decodeResult(t, raw, &result)
	if len(result.Routes) != 1 || result.Routes[0].Method != http.MethodGet || result.Routes[0].Path != catalogPath {
		t.Fatalf("unexpected routes: %+v", result)
	}
}

func TestNativeCatalog(t *testing.T) {
	raw, err := handleMethod(pluginabi.MethodNativeHandle, []byte(`{"Method":"GET","Path":"/v1/model-capabilities","host_callback_id":"request-123"}`), func(method string, request []byte) ([]byte, error) {
		if method != pluginabi.MethodHostModelsList {
			t.Fatalf("unexpected callback %s", method)
		}
		var fields map[string]string
		if err := json.Unmarshal(request, &fields); err != nil {
			t.Fatal(err)
		}
		if len(fields) != 1 || fields["host_callback_id"] != "request-123" {
			t.Fatalf("callback context lost: %s", request)
		}
		return []byte(`{"schema_version":1,"object":"list","data":[{"id":"public-id","object":"model","capabilities":{"context_window":12345},"config":{"override_header":{"Authorization":"SECRET"}}}]}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var result pluginapi.NativeResponse
	decodeResult(t, raw, &result)
	if result.StatusCode != http.StatusOK || result.Headers.Get("Content-Type") != "application/json" || result.Headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected response: %+v", result)
	}
	if strings.Contains(string(result.Body), "SECRET") || strings.Contains(string(result.Body), "config") {
		t.Fatalf("non-allowlisted fields leaked: %s", result.Body)
	}
	var catalog pluginapi.ModelCatalogResponse
	if err := json.Unmarshal(result.Body, &catalog); err != nil {
		t.Fatal(err)
	}
	if len(catalog.Data) != 1 || catalog.Data[0].ID != "public-id" || catalog.Data[0].Capabilities.ContextWindow != 12345 {
		t.Fatalf("unexpected catalog: %+v", catalog)
	}
}

func TestNativeCatalogRejections(t *testing.T) {
	for _, test := range []struct {
		name, request string
		status        int
	}{
		{"path", `{"Method":"GET","Path":"/v1/models"}`, 404},
		{"method", `{"Method":"POST","Path":"/v1/model-capabilities"}`, 405},
		{"query", `{"Method":"GET","Path":"/v1/model-capabilities","Query":{"model":["secret"]}}`, 400},
		{"body", `{"Method":"GET","Path":"/v1/model-capabilities","Body":"e30="}`, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw, err := handleMethod(pluginabi.MethodNativeHandle, []byte(test.request), func(string, []byte) ([]byte, error) { t.Fatal("unexpected host call"); return nil, nil })
			if err != nil {
				t.Fatal(err)
			}
			var response pluginapi.NativeResponse
			decodeResult(t, raw, &response)
			if response.StatusCode != test.status {
				t.Fatalf("status=%d want=%d", response.StatusCode, test.status)
			}
		})
	}
}

func TestNativeCatalogHostFailures(t *testing.T) {
	request := []byte(`{"Method":"GET","Path":"/v1/model-capabilities"}`)
	for _, data := range []string{"", "not-json", `{"schema_version":2,"object":"list","data":[]}`, `{"schema_version":1,"object":"list","data":null}`} {
		raw, err := handleMethod(pluginabi.MethodNativeHandle, request, func(string, []byte) ([]byte, error) { return []byte(data), nil })
		if err != nil {
			t.Fatal(err)
		}
		var response pluginapi.NativeResponse
		decodeResult(t, raw, &response)
		if response.StatusCode != 503 {
			t.Fatalf("accepted invalid host response %q", data)
		}
	}
	raw, err := handleMethod(pluginabi.MethodNativeHandle, request, func(string, []byte) ([]byte, error) { return nil, errors.New("SECRET INTERNAL ERROR") })
	if err != nil {
		t.Fatal(err)
	}
	var response pluginapi.NativeResponse
	decodeResult(t, raw, &response)
	if response.StatusCode != 503 || strings.Contains(string(response.Body), "SECRET") {
		t.Fatalf("unexpected failure response: %+v", response)
	}
}

func TestEmptyCatalog(t *testing.T) {
	raw, err := handleMethod(pluginabi.MethodNativeHandle, []byte(`{"Method":"GET","Path":"/v1/model-capabilities"}`), func(string, []byte) ([]byte, error) {
		return []byte(`{"schema_version":1,"object":"list","data":[]}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var response pluginapi.NativeResponse
	decodeResult(t, raw, &response)
	if response.StatusCode != 200 {
		t.Fatalf("status=%d", response.StatusCode)
	}
}
