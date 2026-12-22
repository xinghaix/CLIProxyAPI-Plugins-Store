// ABI bridge adapted from CLIProxyAPI v8.1.35 examples/plugin/request-lifecycle (MIT).
package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct {
	void* ptr;
	size_t len;
} cliproxy_buffer;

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

static const cliproxy_host_api* stored_host;

static void store_host_api(const cliproxy_host_api* host) {
	stored_host = host;
}

static int call_host_api(const char* method, const uint8_t* request, size_t request_len, cliproxy_buffer* response) {
	if (stored_host == NULL || stored_host->call == NULL) {
		return 1;
	}
	return stored_host->call(stored_host->host_ctx, method, request, request_len, response);
}

static void free_host_buffer(void* ptr, size_t len) {
	if (stored_host != NULL && stored_host->free_buffer != NULL && ptr != NULL) {
		stored_host->free_buffer(ptr, len);
	}
}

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
	OmitBefore             bool `json:"request_interceptor_omit_body_before"`
	Response               bool `json:"response_interceptor"`
	Omit                   bool `json:"response_interceptor_omit_request_bodies"`
	Stream                 bool `json:"response_stream_interceptor"`
	OmitStreamHeader       bool `json:"stream_chunk_omit_request_bodies_on_header_init"`
	RequestLifecyclePlugin bool `json:"request_lifecycle_plugin"`
	ManagementAPI          bool `json:"management_api"`
}

var emptyOK = []byte(`{"ok":true,"result":{}}`)

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	C.store_host_api(host)
	plugin.abi_version = C.uint32_t(pluginabi.ABIVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

// fastSkipMethod avoids C.GoBytes allocation and JSON decoding when no matching
// in-flight attempts exist for the called hot-path hook.
func fastSkipMethod(method string) bool {
	switch method {
	case pluginabi.MethodRequestInterceptBefore:
		return true
	case pluginabi.MethodResponseNormalizeBefore:
		return activeTranslated.Load() == 0
	case pluginabi.MethodResponseInterceptStreamChunk:
		return activeDirectStream.Load() == 0
	case pluginabi.MethodResponseInterceptAfter:
		return activeDirectNonStream.Load() == 0
	case pluginabi.MethodRequestComplete:
		return activeTotal.Load() == 0 && pendingSentTotal.Load() == 0
	case pluginabi.MethodRequestNormalize:
		return ticketsIssued.Load() == 0
	default:
		return false
	}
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
	methodName := C.GoString(method)
	if fastSkipMethod(methodName) {
		writeResponse(response, emptyOK)
		return 0
	}
	var requestBytes []byte
	if request != nil && requestLen > 0 {
		requestBytes = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	raw, errHandle := handleMethod(methodName, requestBytes)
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
func cliproxyPluginShutdown() { shutdownReset() }

var pluginVersion = "0.3.16"

const minPluginSchemaVersion = pluginabi.SchemaVersionResponseInterceptorOmitRequestBodies

func negotiatePluginSchemaVersion(hostSchema uint32) (uint32, error) {
	if hostSchema < minPluginSchemaVersion {
		return 0, fmt.Errorf("unsupported schema or invalid config")
	}
	if hostSchema > pluginabi.SchemaVersion {
		return pluginabi.SchemaVersion, nil
	}
	return hostSchema, nil
}

func handleMethod(method string, raw []byte) ([]byte, error) {
	if fastSkipMethod(method) {
		return emptyOK, nil
	}
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		var req lifecycleRequest
		if json.Unmarshal(raw, &req) != nil {
			return nil, fmt.Errorf("unsupported schema or invalid config")
		}
		schemaVersion, errSchema := negotiatePluginSchemaVersion(req.SchemaVersion)
		if errSchema != nil {
			return nil, errSchema
		}
		var cfg config
		parsedRules, err := cfg.parseRules(req.ConfigYAML)
		if err != nil {
			return nil, err
		}
		if method == pluginabi.MethodPluginRegister {
			reset(parsedRules, cfg)
		} else {
			reconfigure(parsedRules, cfg)
		}
		return okEnvelope(registration{
			SchemaVersion: schemaVersion,
			Metadata: pluginapi.Metadata{
				Name:             "Relay Signature Compat",
				Version:          pluginVersion,
				Author:           "xinghaix",
				GitHubRepository: "https://github.com/xinghaix/CLIProxyAPI-Plugins-Store/tree/main/plugins/relay-signature-compat",
				Logo:             pluginLogoURL,
				ConfigFields: []pluginapi.ConfigField{
					{Name: "rules", Type: pluginapi.ConfigFieldTypeArray, Default: []any{}, Description: "匹配规则数组（支持 Anthropic / Gemini / Vertex 凭证），每项包含 auth-indexes（精确索引）、models（支持 * 通配）与可选 shared-pool（同上游池跨凭证/跨协议共享真实签名）。Each rule requires auth-indexes and models arrays (only models support *) and optional shared-pool boolean."},
					{Name: "cross-protocol-fallback", Type: pluginapi.ConfigFieldTypeString, Default: fallbackModeAuto, Description: "跨协议/跨渠道切换兜底策略：auto（自动清洗外源签名并注入 Gemini 跳过哨兵）、strict（Gemini 目标额外清洗所有未验证历史签名，适合冷启动切渠道救场）、off（关闭）。Cross-protocol fallback mode: auto, strict, or off."},
					{Name: "diagnostics", Type: pluginapi.ConfigFieldTypeBoolean, Default: false, Description: "向 stderr 输出脱敏诊断日志（不含提示词、凭证或签名）。Log sanitized replay status to stderr."},
					{Name: "capture-timeout", Type: pluginapi.ConfigFieldTypeString, Default: "15m", Description: "在途采集超时（1s 至 1h，默认 15m）。Capture deadline: 1s to 1h."},
					{Name: "cache-ttl", Type: pluginapi.ConfigFieldTypeString, Default: "30m", Description: "签名回放缓存有效期（1s 至 24h，默认 30m；活跃命中回放时自动滑动续期）。Signature replay window: 1s to 24h (slides on verified replay hits)."},
					{Name: "max-response-kib", Type: pluginapi.ConfigFieldTypeInteger, Default: 2048, Description: "单次响应采集上限 KiB（1 至 4096，默认 2048）。Per-response limit in KiB: 1 to 4096."},
					{Name: "provenance-ttl", Type: pluginapi.ConfigFieldTypeString, Default: "168h", Description: "脱敏签名归属索引有效期（1m 至 720h，默认 168h 即 7 天；独立于热缓存 cache-ttl，活跃命中时自动滑动续期）。Redacted provenance TTL: 1m to 720h (default 168h / 7d)."},
					{Name: "provenance-persistence", Type: pluginapi.ConfigFieldTypeString, Default: persistenceModeAuto, Description: "归属索引冷快照持久化：auto（默认启用，仅落盘 sha256 脱敏摘要，绝不落盘明文签名或思考内容；热路径零磁盘 I/O）、off（纯内存）。Cold snapshot persistence for redacted provenance digests: auto or off."},
					{Name: "provenance-file", Type: pluginapi.ConfigFieldTypeString, Default: "", Description: "可选自定义归属索引快照文件路径（留空自动使用用户缓存目录 relay-signature-compat/provenance-v1.json 或环境变量 RELAY_SIGNATURE_COMPAT_PROVENANCE_FILE）。Optional custom snapshot file path."},
					{Name: "provenance-flush-interval", Type: pluginapi.ConfigFieldTypeString, Default: "5m", Description: "归属索引有变更时的后台异步刷盘最小间隔（10s 至 1h，默认 5m；优雅停机自动同步刷盘）。Minimum async flush interval for dirty provenance snapshots: 10s to 1h."},
				},
			},
			Capabilities: registrationCapability{
				Normalize:              true,
				Before:                 true,
				RequestInterceptor:     true,
				OmitBefore:             true,
				Response:               true,
				Omit:                   true,
				Stream:                 true,
				OmitStreamHeader:       true,
				RequestLifecyclePlugin: true,
				ManagementAPI:          true,
			},
		})
	case pluginabi.MethodPluginQuiesce:
		mgmtHub.notifyShutdown()
		return emptyOK, nil
	case pluginabi.MethodManagementRegister:
		return okEnvelope(managementRegistration())
	case pluginabi.MethodManagementHandle:
		return handleManagement(raw)
	case pluginabi.MethodRequestNormalize:
		var r pluginapi.RequestTransformRequest
		if json.Unmarshal(raw, &r) != nil {
			return nil, fmt.Errorf("bad transform")
		}
		if out := normalize(r); out != nil {
			return okEnvelope(pluginapi.PayloadResponse{Body: out})
		}
		return emptyOK, nil
	case pluginabi.MethodResponseNormalizeBefore:
		if err := observeRaw(raw); err != nil {
			return nil, err
		}
		return emptyOK, nil
	case pluginabi.MethodRequestInterceptBefore:
		return emptyOK, nil
	case pluginabi.MethodRequestInterceptAfter:
		var r pluginapi.RequestInterceptRequest
		if json.Unmarshal(raw, &r) != nil {
			return nil, fmt.Errorf("bad request")
		}
		if out := after(r); out != nil {
			return okEnvelope(pluginapi.RequestInterceptResponse{Body: out})
		}
		return emptyOK, nil
	case pluginabi.MethodResponseInterceptAfter:
		var r struct {
			RequestID  string
			Kind       string
			StatusCode int
			Stream     bool
			Body       []byte
		}
		if json.Unmarshal(raw, &r) != nil {
			return nil, fmt.Errorf("bad response")
		}
		if r.Kind == pluginapi.ResponseInterceptKindExecution && r.StatusCode == 200 && !r.Stream {
			capture(r.RequestID, r.Body, false)
		}
		return emptyOK, nil
	case pluginabi.MethodResponseInterceptStreamChunk:
		var r struct {
			RequestID string
			Body      []byte
		}
		if json.Unmarshal(raw, &r) != nil {
			return nil, fmt.Errorf("bad chunk")
		}
		chunk(r.RequestID, r.Body)
		return emptyOK, nil
	case pluginabi.MethodRequestComplete:
		var r struct {
			RequestID  string
			StatusCode int
			Error      string
		}
		if json.Unmarshal(raw, &r) == nil && r.RequestID != "" {
			completeRequestWithStatus(r.RequestID, r.StatusCode, r.Error)
		}
		return emptyOK, nil
	default:
		return errorEnvelope("unknown_method", "unsupported"), nil
	}
}

func callHost(method string, payload any) (json.RawMessage, error) {
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	cMethod := C.CString(method)
	defer C.free(unsafe.Pointer(cMethod))
	var response C.cliproxy_buffer
	var request *C.uint8_t
	if len(rawPayload) > 0 {
		allocated := C.CBytes(rawPayload)
		if allocated == nil {
			return nil, fmt.Errorf("allocate host callback request")
		}
		defer C.free(allocated)
		request = (*C.uint8_t)(allocated)
	}
	code := C.call_host_api(cMethod, request, C.size_t(len(rawPayload)), &response)
	var rawResponse []byte
	if response.ptr != nil {
		if response.len > 0 {
			rawResponse = C.GoBytes(response.ptr, C.int(response.len))
		}
		C.free_host_buffer(response.ptr, response.len)
	}
	if len(rawResponse) == 0 {
		return nil, fmt.Errorf("host callback %s returned no response, code=%d", method, int(code))
	}
	var result envelope
	if err := json.Unmarshal(rawResponse, &result); err != nil {
		return nil, err
	}
	if code != 0 || !result.OK {
		if result.Error != nil {
			return nil, fmt.Errorf("%s: %s", result.Error.Code, result.Error.Message)
		}
		return nil, fmt.Errorf("host callback %s failed", method)
	}
	return append(json.RawMessage(nil), result.Result...), nil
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
