//go:build linux && cgo

// Package main implements the optional DeepSeek tools passthrough plugin.
package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct { void* ptr; size_t len; } cliproxy_buffer;
typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);
typedef struct {
 uint32_t abi_version;
 void* host_ctx;
 cliproxy_host_call_fn call;
 cliproxy_host_free_fn free_buffer;
} cliproxy_host_api;
typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);
typedef struct {
 uint32_t abi_version;
 cliproxy_plugin_call_fn call;
 cliproxy_plugin_free_fn free_buffer;
 cliproxy_plugin_shutdown_fn shutdown;
} cliproxy_plugin_api;
extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);
static int tools_host_call(cliproxy_host_api* host, const char* method, const uint8_t* request, size_t len, cliproxy_buffer* response) {
 return host->call(host->host_ctx, method, request, len, response);
}
static void tools_host_free(cliproxy_host_api* host, cliproxy_buffer response) {
 host->free_buffer(response.ptr, response.len);
}
*/
import "C"

import (
	"fmt"
	"sync"
	"unsafe"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

var hostState struct {
	sync.RWMutex
	api   C.cliproxy_host_api
	ready bool
}

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if host == nil || plugin == nil || host.abi_version != C.uint32_t(pluginabi.ABIVersion) || host.call == nil || host.free_buffer == nil {
		return 1
	}
	hostState.Lock()
	hostState.api = *host
	hostState.ready = true
	hostState.Unlock()
	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response == nil {
		return 1
	}
	response.ptr, response.len = nil, 0
	if method == nil || uint64(requestLen) > uint64(maxABIBytes) || (request == nil && requestLen != 0) {
		writeResponse(response, errorEnvelope("invalid_request", "invalid plugin request"))
		return 1
	}
	var raw []byte
	if requestLen > 0 {
		raw = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	result, err := handleMethod(C.GoString(method), raw, callHost)
	if err != nil {
		writeResponse(response, errorEnvelope("plugin_error", err.Error()))
		return 1
	}
	writeResponse(response, result)
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, length C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
	_ = length
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {
	hostState.Lock()
	hostState.ready = false
	hostState.Unlock()
}

func callHost(method string, request []byte) ([]byte, error) {
	hostState.RLock()
	defer hostState.RUnlock()
	if !hostState.ready {
		return nil, fmt.Errorf("DeepSeek tools host unavailable")
	}
	cMethod := C.CString(method)
	defer C.free(unsafe.Pointer(cMethod))
	var cRequest unsafe.Pointer
	if len(request) > 0 {
		cRequest = C.CBytes(request)
		defer C.free(cRequest)
	}
	var response C.cliproxy_buffer
	status := C.tools_host_call(&hostState.api, cMethod, (*C.uint8_t)(cRequest), C.size_t(len(request)), &response)
	if response.ptr != nil {
		defer C.tools_host_free(&hostState.api, response)
	}
	if uint64(response.len) > uint64(maxABIBytes) {
		return nil, fmt.Errorf("DeepSeek tools response too large")
	}
	if response.ptr == nil {
		return nil, fmt.Errorf("DeepSeek tools host returned no response")
	}
	raw := C.GoBytes(response.ptr, C.int(response.len))
	var envelope pluginabi.Envelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("decode tools host response: %w", err)
	}
	if status != 0 || !envelope.OK {
		// Do not forward internal host errors or credentials to client responses.
		return nil, fmt.Errorf("DeepSeek tools host request failed")
	}
	return envelope.Result, nil
}

func okEnvelope(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(pluginabi.Envelope{OK: true, Result: raw})
}

func errorEnvelope(code, message string) []byte {
	raw, _ := json.Marshal(pluginabi.Envelope{Error: pluginabi.NewError(code, message, 503)})
	return raw
}

func writeResponse(response *C.cliproxy_buffer, raw []byte) {
	if response == nil || len(raw) == 0 {
		return
	}
	response.ptr = C.CBytes(raw)
	response.len = C.size_t(len(raw))
}
