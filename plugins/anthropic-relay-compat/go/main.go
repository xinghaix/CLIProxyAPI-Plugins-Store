// ABI bridge adapted from CLIProxyAPI v8.1.27 examples/plugin/request-lifecycle (MIT).
package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct {
	void* ptr;
	size_t len;
} cliproxy_buffer;

typedef struct {
	uint32_t abi_version;
	void* host_ctx;
	void* call;
	void* free_buffer;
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
*/
import "C"

import (
	"encoding/json"
	"fmt"

	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type lifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

type registrationCapability struct {
	Normalize              bool `json:"request_normalizer"`
	Before                 bool `json:"response_before_translator"`
	RequestInterceptor     bool `json:"request_interceptor"`
	Response               bool `json:"response_interceptor"`
	Omit                   bool `json:"response_interceptor_omit_request_bodies"`
	Stream                 bool `json:"response_stream_interceptor"`
	RequestLifecyclePlugin bool `json:"request_lifecycle_plugin"`
}

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(_ *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeResponse(response, errorEnvelope("invalid_method", "method is required"))
		return 1
	}
	var requestBytes []byte
	if request != nil && requestLen > 0 {
		requestBytes = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	raw, errHandle := handleMethod(C.GoString(method), requestBytes)
	if errHandle != nil {
		writeResponse(response, errorEnvelope("plugin_error", errHandle.Error()))
		return 1
	}
	writeResponse(response, raw)
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, len C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
	_ = len
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() { reset(nil, config{}) }

var pluginVersion = "0.2.3"

func handleMethod(method string, raw []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		var req lifecycleRequest
		if json.Unmarshal(raw, &req) != nil || req.SchemaVersion < pluginabi.SchemaVersion {
			return nil, fmt.Errorf("unsupported schema or invalid config")
		}
		var cfg config
		rules, err := cfg.parseRules(req.ConfigYAML)
		if err != nil {
			return nil, err
		}
		reset(rules, cfg)
		return okEnvelope(registration{SchemaVersion: pluginabi.SchemaVersion, Metadata: pluginapi.Metadata{Name: "anthropic-relay-compat", Version: pluginVersion, Author: "xinghaix", GitHubRepository: "https://github.com/xinghaix/CLIProxyAPI-Plugins-Store",
			ConfigFields: []pluginapi.ConfigField{{Name: "rules", Type: pluginapi.ConfigFieldTypeArray, Description: `Each rule requires auth-indexes and models arrays. Only models support *.`}, {Name: "diagnostics", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Log replay status only (no prompt, credential or signature)."},
				{Name: "capture-timeout", Type: pluginapi.ConfigFieldTypeString, Description: "Capture deadline: 1s to 1h (default 15m)."},
				{Name: "cache-ttl", Type: pluginapi.ConfigFieldTypeString, Description: "Signature replay window: 1s to 24h (default 30m)."},
				{Name: "max-response-kib", Type: pluginapi.ConfigFieldTypeInteger, Description: "Per-response limit in KiB: 1 to 4096 (default 2048)."},
			}}, Capabilities: registrationCapability{Normalize: true, Before: true, RequestInterceptor: true, Stream: true, Response: true, Omit: true, RequestLifecyclePlugin: true}})
	case pluginabi.MethodRequestNormalize:
		var r pluginapi.RequestTransformRequest
		if json.Unmarshal(raw, &r) != nil {
			return nil, fmt.Errorf("bad transform")
		}
		return okEnvelope(pluginapi.PayloadResponse{Body: normalize(r)})
	case pluginabi.MethodResponseNormalizeBefore:
		var r pluginapi.ResponseTransformRequest
		if json.Unmarshal(raw, &r) != nil {
			return nil, fmt.Errorf("bad response transform")
		}
		observe(r)
		return okEnvelope(pluginapi.PayloadResponse{})
	case pluginabi.MethodRequestInterceptBefore:
		return okEnvelope(pluginapi.RequestInterceptResponse{})
	case pluginabi.MethodRequestInterceptAfter:
		var r pluginapi.RequestInterceptRequest
		if json.Unmarshal(raw, &r) != nil {
			return nil, fmt.Errorf("bad request")
		}
		return okEnvelope(pluginapi.RequestInterceptResponse{Body: after(r)})
	case pluginabi.MethodResponseInterceptAfter:
		var r pluginapi.ResponseInterceptRequest
		if json.Unmarshal(raw, &r) != nil {
			return nil, fmt.Errorf("bad response")
		}
		if r.Kind == pluginapi.ResponseInterceptKindExecution && r.StatusCode == 200 && !r.Stream {
			capture(r.RequestID, r.Body, false)
		}
		return okEnvelope(pluginapi.ResponseInterceptResponse{})
	case pluginabi.MethodResponseInterceptStreamChunk:
		var r pluginapi.StreamChunkInterceptRequest
		if json.Unmarshal(raw, &r) != nil {
			return nil, fmt.Errorf("bad chunk")
		}
		chunk(r.RequestID, r.Body)
		return okEnvelope(pluginapi.StreamChunkInterceptResponse{})
	case pluginabi.MethodRequestComplete:
		var r pluginapi.RequestCompletion
		if json.Unmarshal(raw, &r) == nil {
			mu.Lock()
			delete(active, r.RequestID)
			mu.Unlock()
		}
		return okEnvelope(struct{}{})
	default:
		return errorEnvelope("unknown_method", "unsupported"), nil
	}
}
func okEnvelope(v any) ([]byte, error) {
	raw, errMarshal := json.Marshal(v)
	if errMarshal != nil {
		return nil, errMarshal
	}
	return json.Marshal(envelope{OK: true, Result: raw})
}

func errorEnvelope(code, message string) []byte {
	raw, errMarshal := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: message}})
	if errMarshal != nil {
		return []byte(`{"ok":false,"error":{"code":"plugin_error","message":"encode error"}}`)
	}
	return raw
}

func writeResponse(response *C.cliproxy_buffer, raw []byte) {
	if response == nil || len(raw) == 0 {
		return
	}
	ptr := C.CBytes(raw)
	if ptr == nil {
		return
	}
	response.ptr = ptr
	response.len = C.size_t(len(raw))
}
