package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct { void* ptr; size_t len; } cliproxy_buffer;
typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);
typedef struct { uint32_t abi_version; void* host_ctx; cliproxy_host_call_fn call; cliproxy_host_free_fn free_buffer; } cliproxy_host_api;
typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);
typedef struct { uint32_t abi_version; cliproxy_plugin_call_fn call; cliproxy_plugin_free_fn free_buffer; cliproxy_plugin_shutdown_fn shutdown; } cliproxy_plugin_api;
extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);

static const cliproxy_host_api* stored_host;
static void store_host_api(const cliproxy_host_api* host) { stored_host = host; }
static int call_host_api(const char* method, const uint8_t* request, size_t request_len, cliproxy_buffer* response) {
    if (stored_host == NULL || stored_host->call == NULL) { return 1; }
    return stored_host->call(stored_host->host_ctx, method, request, request_len, response);
}
static void free_host_buffer(void* ptr, size_t len) {
    if (stored_host != NULL && stored_host->free_buffer != NULL && ptr != NULL) { stored_host->free_buffer(ptr, len); }
}
*/
import "C"

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unsafe"

	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-credential-splitter/go/internal/credentials"
)

const (
	pluginID     = "cpa-credential-splitter"
	pluginName   = "CPA Credential Importer"
	maxBodyBytes = 4 << 20
	pagePath     = "/v0/resource/plugins/" + pluginID + resourcePath
	postPath     = "/v0/management" + actionPath
	resourcePath = "/split"
	actionPath   = "/cpa-credential-splitter/split"
	abiVersion   = 1
)

var pluginVersion = "0.2.1"

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}
type envelopeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type registration struct {
	SchemaVersion int          `json:"schema_version"`
	Metadata      metadata     `json:"metadata"`
	Capabilities  capabilities `json:"capabilities"`
}
type metadata struct {
	Name             string `json:"Name"`
	Version          string `json:"Version"`
	Author           string `json:"Author"`
	GitHubRepository string `json:"GitHubRepository"`
	ConfigFields     []any  `json:"ConfigFields"`
}
type capabilities struct {
	ManagementAPI bool `json:"management_api"`
}
type managementRoute struct {
	Method string
	Path   string
}
type managementRegistration struct {
	Routes    []managementRoute    `json:"routes"`
	Resources []managementResource `json:"resources,omitempty"`
}
type managementResource struct {
	Path        string `json:"Path"`
	Menu        string `json:"Menu"`
	Description string `json:"Description"`
}
type managementRequest struct {
	Method string
	Path   string
	Body   []byte
}

type managementResponse struct {
	StatusCode int         `json:"StatusCode"`
	Headers    http.Header `json:"Headers"`
	Body       []byte      `json:"Body"`
}
type splitRequest struct {
	Text   string `json:"text"`
	Import bool   `json:"import"`
}
type splitResult struct {
	Count       int                   `json:"count"`
	Records     []credentials.Summary `json:"records"`
	Skipped     []int                 `json:"skipped,omitempty"`
	Imported    []string              `json:"imported"`
	FailedIndex int                   `json:"failed_index,omitempty"`
	Error       string                `json:"error,omitempty"`
}

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	C.store_host_api(host)
	plugin.abi_version = C.uint32_t(abiVersion)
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
	// The host wraps the body in a base64-encoded RPC request.
	if requestLen > 8<<20 {
		raw, _ := okEnvelope(jsonResponse(http.StatusRequestEntityTooLarge, map[string]string{"error": "RPC request too large"}))
		writeResponse(response, raw)
		return 0
	}
	var raw []byte
	if request != nil && requestLen > 0 {
		raw = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	result, err := handleMethod(C.GoString(method), raw)
	if err != nil {
		writeResponse(response, errorEnvelope("plugin_error", err.Error()))
		return 1
	}
	writeResponse(response, result)
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, _ C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {}

func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case "plugin.register", "plugin.reconfigure":
		return okEnvelope(registration{
			SchemaVersion: 1,
			Metadata: metadata{
				Name: pluginName, Version: pluginVersion, Author: "JemmyIndex",
				GitHubRepository: "https://github.com/xinghaix/CLIProxyAPI-Plugins-Store/tree/main/plugins/cpa-credential-splitter",
				ConfigFields:     []any{},
			},
			Capabilities: capabilities{ManagementAPI: true},
		})
	case "plugin.quiesce":
		return okEnvelope(struct{}{})
	case "management.register":
		return okEnvelope(managementRegistration{
			Routes:    []managementRoute{{Method: http.MethodPost, Path: actionPath}},
			Resources: []managementResource{{Path: resourcePath, Menu: "Credential Import", Description: "Extracts JSON credentials from mixed text and optionally imports them into CPA's local auth directory."}}})
	case "management.handle":
		return handleManagement(request)
	default:
		return errorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

type hostAuthSaveRequest struct {
	Name string          `json:"name"`
	JSON json.RawMessage `json:"json"`
}

type hostCall func(string, any) (json.RawMessage, error)

func handleManagement(raw []byte) ([]byte, error) {
	var req managementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, fmt.Errorf("decode management request: %w", err)
	}
	return okEnvelope(serve(req, callHost))
}

func serve(req managementRequest, host hostCall) managementResponse {
	fail := func(status int, msg string) managementResponse {
		return jsonResponse(status, map[string]string{"error": msg})
	}
	path := strings.TrimRight(req.Path, "/")
	switch path {
	case pagePath:
		if req.Method == http.MethodGet {
			return htmlResponse()
		}
	case postPath, actionPath:
		if req.Method == http.MethodPost {
			return split(req.Body, host)
		}
	default:
		return fail(http.StatusNotFound, "Route not found")
	}
	return fail(http.StatusMethodNotAllowed, "Method not allowed")
}

func split(body []byte, host hostCall) managementResponse {
	if len(body) > maxBodyBytes {
		return jsonResponse(http.StatusRequestEntityTooLarge, map[string]string{"error": "请求超过 4 MiB / Request exceeds 4 MiB"})
	}
	var input splitRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF {
		return jsonResponse(http.StatusBadRequest, map[string]string{"error": "无效请求 / Invalid JSON request"})
	}
	records, err := credentials.ExtractJSON(input.Text)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, credentials.ErrTooLarge) || errors.Is(err, credentials.ErrTooMany) {
			status = http.StatusRequestEntityTooLarge
		}
		return jsonResponse(status, map[string]string{"error": err.Error()})
	}
	result := splitResult{Imported: []string{}}
	var valid []credentials.Record
	for _, r := range records {
		if r.Provider() == "" {
			result.Skipped = append(result.Skipped, r.Index)
			continue
		}
		valid = append(valid, r)
		result.Records = append(result.Records, r.Summary())
	}
	result.Count = len(valid)
	if result.Count == 0 {
		result.Error = "未找到包含有效 type 的对象 / No objects with a valid type"
		return jsonResponse(http.StatusBadRequest, result)
	}
	if input.Import {
		for _, r := range valid {
			name := r.Filename()
			raw, err := json.Marshal(r.Data)
			if err != nil {
				result.Error = "无法编码记录 / Could not encode record"
				result.FailedIndex = r.Index
				return jsonResponse(http.StatusInternalServerError, result)
			}
			reply, err := host("host.auth.save", hostAuthSaveRequest{Name: name, JSON: raw})
			if err != nil {
				result.Error = "host.auth.save: " + saveErrorSummary(err)
				result.FailedIndex = r.Index
				return jsonResponse(http.StatusBadGateway, result)
			}
			var saved struct{ Name string }
			if json.Unmarshal(reply, &saved) == nil && saved.Name != "" {
				name = saved.Name
			}
			result.Imported = append(result.Imported, name)
		}
	}
	return jsonResponse(http.StatusOK, result)
}

// Host messages can include disk paths, credential values or request fragments.
// Forward only known diagnostic phrases, never arbitrary host text.
func saveErrorSummary(err error) string {
	msg := strings.ToLower(err.Error())
	for _, phrase := range []string{
		"permission denied", "access is denied", "no space left on device", "not enough space", "disk full",
		"read-only file system", "no such file or directory", "invalid auth weight", "invalid auth file name",
		"invalid auth json", "invalid auth file", "auth directory is unavailable", "core auth manager unavailable",
		"unsupported host callback", "unknown_method", "unknown method", "host callback returned no response",
		"failed to write auth file", "deadline exceeded", "timeout",
	} {
		if strings.Contains(msg, phrase) {
			return phrase
		}
	}
	return "保存失败，请检查 CPA 日志 / Save failed, check CPA logs"
}

func callHost(method string, payload any) (json.RawMessage, error) {
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal host callback: %w", err)
	}
	cMethod := C.CString(method)
	defer C.free(unsafe.Pointer(cMethod))
	var response C.cliproxy_buffer
	var requestPtr *C.uint8_t
	if len(rawPayload) > 0 {
		ptr := C.CBytes(rawPayload)
		if ptr == nil {
			return nil, fmt.Errorf("allocate host callback payload")
		}
		defer C.free(ptr)
		requestPtr = (*C.uint8_t)(ptr)
	}
	callCode := C.call_host_api(cMethod, requestPtr, C.size_t(len(rawPayload)), &response)
	var rawResponse []byte
	if response.ptr != nil && response.len > 0 {
		rawResponse = C.GoBytes(response.ptr, C.int(response.len))
	}
	if response.ptr != nil {
		C.free_host_buffer(response.ptr, response.len)
	}
	if len(rawResponse) == 0 {
		return nil, fmt.Errorf("host callback returned no response, code=%d", int(callCode))
	}
	var env envelope
	if err := json.Unmarshal(rawResponse, &env); err != nil {
		return nil, fmt.Errorf("decode host callback response: %w", err)
	}
	if !env.OK {
		if env.Error != nil {
			return nil, fmt.Errorf("%s: %s", env.Error.Code, env.Error.Message)
		}
		return nil, fmt.Errorf("host callback failed")
	}
	if callCode != 0 {
		return nil, fmt.Errorf("host callback returned code=%d", int(callCode))
	}
	return env.Result, nil
}

func responseHeaders(contentType string) http.Header {
	h := make(http.Header)
	h.Set("Content-Type", contentType+"; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	return h
}

func jsonResponse(status int, value any) managementResponse {
	raw, _ := json.Marshal(value)
	return managementResponse{StatusCode: status, Headers: responseHeaders("application/json"), Body: raw}
}

//go:embed page.html
var page string

func htmlResponse() managementResponse {
	nonce := rand.Text()
	headers := responseHeaders("text/html")
	headers.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; connect-src 'self'; base-uri 'none'; form-action 'none'")
	html := strings.NewReplacer("{{nonce}}", nonce, "{{pagePath}}", pagePath, "{{postPath}}", postPath).Replace(page)
	return managementResponse{StatusCode: http.StatusOK, Headers: headers, Body: []byte(html)}
}

func okEnvelope(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(envelope{OK: true, Result: raw})
	return out, err
}
func errorEnvelope(code, message string) []byte {
	raw, _ := json.Marshal(envelope{OK: false, Error: &envelopeError{Code: code, Message: message}})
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
