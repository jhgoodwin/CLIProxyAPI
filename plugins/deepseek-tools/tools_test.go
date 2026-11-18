//go:build linux && cgo

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func testKey(t *testing.T) string {
	t.Helper()
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}
func decodeNative(t *testing.T, raw []byte, err error) pluginapi.NativeResponse {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var env pluginabi.Envelope
	if json.Unmarshal(raw, &env) != nil || !env.OK {
		t.Fatal("invalid native envelope")
	}
	var response pluginapi.NativeResponse
	if err := json.Unmarshal(env.Result, &response); err != nil {
		t.Fatal(err)
	}
	return response
}
func nativeResult(t *testing.T, req pluginapi.NativeRequest, host hostCaller) pluginapi.NativeResponse {
	t.Helper()
	raw, err := handleNative(req, "test-callback", host)
	return decodeNative(t, raw, err)
}
func fakeHTTPHost(t *testing.T, ctx context.Context) hostCaller {
	t.Helper()
	return func(method string, raw []byte) ([]byte, error) {
		if method != pluginabi.MethodHostHTTPDo {
			return nil, errors.New("unexpected callback")
		}
		var r struct {
			HostCallbackID   string `json:"host_callback_id"`
			Method           string
			URL              string
			Headers          http.Header
			Body             []byte
			DisableRedirects bool  `json:"disable_redirects"`
			MaxResponseBytes int64 `json:"max_response_bytes"`
			SuppressLogging  bool  `json:"suppress_logging"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		if r.HostCallbackID != "test-callback" || !r.DisableRedirects || !r.SuppressLogging || r.MaxResponseBytes != maxBodyBytes {
			t.Error("missing safe host HTTP options")
		}
		request, err := http.NewRequestWithContext(ctx, r.Method, r.URL, bytes.NewReader(r.Body))
		if err != nil {
			return nil, err
		}
		request.Header = r.Headers
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		response, err := client.Do(request)
		if err != nil {
			return nil, err
		}
		defer func() {
			if err := response.Body.Close(); err != nil {
				t.Error(err)
			}
		}()
		body, err := io.ReadAll(io.LimitReader(response.Body, r.MaxResponseBytes+1))
		if err != nil {
			return nil, err
		}
		if int64(len(body)) > r.MaxResponseBytes {
			return nil, errors.New("too large")
		}
		return json.Marshal(pluginapi.HTTPResponse{StatusCode: response.StatusCode, Headers: response.Header, Body: body})
	}
}
func multipartBody(t *testing.T) ([]byte, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if err := w.SetBoundary("deepseek-test-boundary"); err != nil {
		t.Fatal(err)
	}
	part, err := w.CreateFormFile("file", "sample.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte{0, 1, 2, 255, '\r', '\n'}); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteField("language", "en"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes(), w.FormDataContentType()
}
func TestAllSixRoutesExactPassthrough(t *testing.T) {
	upstreamKey := testKey(t)
	clientKey := testKey(t)
	t.Setenv("DEEPSEEK_TOOLS_TEST_KEY", upstreamKey)
	multipartBytes, multipartType := multipartBody(t)
	for _, route := range routes {
		t.Run(route.path, func(t *testing.T) {
			body := []byte("{ \"query\": \"test\", \"stream\": false }\n")
			contentType := "application/json"
			if route.path == "/v1/tools/ocr" || route.path == "/v1/tools/asr" {
				body = multipartBytes
				contentType = multipartType
			}
			if route.method == http.MethodGet {
				body = nil
				contentType = ""
			}
			responseBody := []byte("{\"result\": \"unchanged\"}\n")
			responseType := "application/json"
			status := http.StatusOK
			if route.path == "/v1/tools/tts" {
				responseBody = []byte{0, 255, 1, 2}
				responseType = "audio/mpeg"
			}
			if route.path == "/v1/tools/fetch" {
				status = http.StatusUnprocessableEntity
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if r.Method != route.method || r.URL.Path != route.upstream || !bytes.Equal(got, body) || r.Header.Get("Content-Type") != contentType {
					t.Error("request path/method/body/content-type changed")
				}
				if r.Header.Get("Authorization") != "Bearer "+upstreamKey {
					t.Error("upstream credential not installed")
				}
				if r.Header.Get("X-Api-Key") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Hop") != "" || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("X-Dsh-Auth-Token") != "" {
					t.Error("client credentials or hop header leaked")
				}
				if r.URL.Query().Get("safe") != "yes" || r.URL.Query().Get("api_key") != "" {
					t.Error("query filtering incorrect")
				}
				w.Header().Set("Content-Type", responseType)
				w.Header().Set("Retry-After", "7")
				w.Header().Set("X-Request-Id", "upstream-id")
				w.Header().Set("Authorization", upstreamKey)
				w.Header().Set("x-dSh-aUtH-tOkEn", upstreamKey)
				w.Header().Set("Set-Cookie", "private")
				w.Header().Set("Connection", "X-Hop")
				w.Header().Set("X-Hop", "private")
				w.WriteHeader(status)
				if _, err := w.Write(responseBody); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			if err := configure([]byte("upstream_url: " + server.URL + "\napi_key_env: DEEPSEEK_TOOLS_TEST_KEY\n")); err != nil {
				t.Fatal(err)
			}
			req := pluginapi.NativeRequest{Method: route.method, Path: route.path, Body: body, Headers: http.Header{"Content-Type": {contentType}, "Authorization": {"Bearer " + clientKey}, "X-Api-Key": {clientKey}, "x-dSh-aUtH-tOkEn": {clientKey}, "Cookie": {"private"}, "Proxy-Authorization": {clientKey}, "Connection": {"X-Hop"}, "X-Hop": {"private"}}, Query: url.Values{"safe": {"yes"}, "api_key": {clientKey}}}
			response := nativeResult(t, req, fakeHTTPHost(t, context.Background()))
			if response.StatusCode != status || !bytes.Equal(response.Body, responseBody) || response.Headers.Get("Content-Type") != responseType || response.Headers.Get("Retry-After") != "7" || response.Headers.Get("X-Request-Id") != "upstream-id" {
				t.Error("response body/status/relevant headers changed")
			}
			if response.Headers.Get("Authorization") != "" || response.Headers.Get("Set-Cookie") != "" || response.Headers.Get("X-Hop") != "" || response.Headers.Get("X-Dsh-Auth-Token") != "" {
				t.Error("upstream credentials or hop headers leaked")
			}
		})
	}
}
func TestRedirectDenied(t *testing.T) {
	t.Setenv("DEEPSEEK_TOOLS_TEST_KEY", testKey(t))
	hits := 0
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, destination.URL, 307) }))
	defer origin.Close()
	if err := configure([]byte("upstream_url: " + origin.URL + "\napi_key_env: DEEPSEEK_TOOLS_TEST_KEY")); err != nil {
		t.Fatal(err)
	}
	response := nativeResult(t, pluginapi.NativeRequest{Method: "POST", Path: "/v1/tools/search"}, fakeHTTPHost(t, context.Background()))
	if response.StatusCode != 502 || hits != 0 || response.Headers.Get("Location") != "" {
		t.Fatal("redirect not rejected")
	}
}
func TestConfigAndFailuresSafe(t *testing.T) {
	t.Setenv("DEEPSEEK_TOOLS_TEST_KEY", testKey(t))
	called := false
	host := func(string, []byte) ([]byte, error) { called = true; return nil, errors.New("private host error") }
	req := pluginapi.NativeRequest{Method: "POST", Path: "/v1/tools/search"}
	for _, cfg := range []string{"upstream_url: http://remote.invalid", "upstream_url: https://api.deepseek.com/path", "upstream_url: https://user@api.deepseek.com", "upstream_url: https://api.deepseek.com?key=private", "api_key_env: BAD-NAME", "api_key_env: DEEPSEEK_TOOLS_TEST_KEY\nauth_index: index", "upstream_url: ["} {
		if err := configure([]byte("api_key_env: DEEPSEEK_TOOLS_TEST_KEY")); err != nil {
			t.Fatal(err)
		}
		if err := configure([]byte(cfg)); err == nil {
			t.Fatal("invalid config accepted")
		}
		if response := nativeResult(t, req, host); response.StatusCode != 503 {
			t.Fatal("invalid config did not fail closed")
		}
	}
	if err := configure(nil); err != nil {
		t.Fatal(err)
	}
	if response := nativeResult(t, req, host); response.StatusCode != 503 || called {
		t.Fatal("unconfigured key reached upstream")
	}
	if err := configure([]byte("api_key_env: DEEPSEEK_TOOLS_TEST_KEY")); err != nil {
		t.Fatal(err)
	}
	response := nativeResult(t, req, host)
	if response.StatusCode != 502 || bytes.Contains(response.Body, []byte("private")) {
		t.Fatal("transport error not safely mapped")
	}
	req.Path = "/v1/chat/completions"
	if nativeResult(t, req, host).StatusCode != 404 {
		t.Fatal("unknown route allowed")
	}
	req.Path = "/v1/tools/search"
	req.Method = "GET"
	if nativeResult(t, req, host).StatusCode != 405 {
		t.Fatal("wrong method allowed")
	}
	req.Method = "POST"
	req.Body = make([]byte, maxBodyBytes+1)
	if nativeResult(t, req, host).StatusCode != 413 {
		t.Fatal("oversize request allowed")
	}
}
func TestHostCredentialReferenceAndRegistration(t *testing.T) {
	key := testKey(t)
	if err := configure([]byte("auth_index: selected-account")); err != nil {
		t.Fatal(err)
	}
	host := func(method string, raw []byte) ([]byte, error) {
		if method != pluginabi.MethodHostAuthGet {
			t.Fatal("unexpected callback")
		}
		var req pluginapi.HostAuthGetRequest
		if json.Unmarshal(raw, &req) != nil || req.AuthIndex != "selected-account" {
			t.Fatal("wrong explicit credential reference")
		}
		return json.Marshal(map[string]any{"json": map[string]string{"api_key": key}})
	}
	settings.RLock()
	cfg := settings.value
	settings.RUnlock()
	got, err := upstreamKey(cfg, host)
	if err != nil || got != key {
		t.Fatal("credential reference failed")
	}
	raw, err := handleMethod(pluginabi.MethodNativeRegister, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var env pluginabi.Envelope
	var registered struct {
		Routes []struct{ Method, Path string }
	}
	if json.Unmarshal(raw, &env) != nil || json.Unmarshal(env.Result, &registered) != nil || len(registered.Routes) != 6 {
		t.Fatal("six exact routes not registered")
	}
	for i, r := range registered.Routes {
		if r.Method != routes[i].method || r.Path != routes[i].path {
			t.Fatal("route registration differs")
		}
	}
	registration, _ := json.Marshal(map[string]any{"schema_version": 6})
	if _, err := handleMethod(pluginabi.MethodPluginRegister, registration, nil); err == nil {
		t.Fatal("old host accepted")
	}
}
