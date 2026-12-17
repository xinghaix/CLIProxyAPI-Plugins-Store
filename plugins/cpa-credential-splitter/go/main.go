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
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"cpa-credential-splitter/internal/credentials"
)

const (
	pluginName   = "cpa-credential-splitter"
	resourcePath = "/split"
	abiVersion   = 1
)

var pluginVersion = "0.2.0"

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
type managementRegistration struct {
	Resources []managementResource `json:"resources,omitempty"`
}
type managementResource struct {
	Path        string `json:"Path"`
	Menu        string `json:"Menu"`
	Description string `json:"Description"`
}
type managementRequest struct {
	Method  string      `json:"Method"`
	Path    string      `json:"Path"`
	Headers http.Header `json:"Headers"`
	Query   url.Values  `json:"Query"`
	Body    []byte      `json:"Body"`
}
type managementResponse struct {
	StatusCode int         `json:"StatusCode"`
	Headers    http.Header `json:"Headers"`
	Body       []byte      `json:"Body"`
}
type splitRequest struct {
	Text       string `json:"text"`
	OutputDir  string `json:"output_dir,omitempty"`
	WriteFiles bool   `json:"write_files,omitempty"`
	Import     bool   `json:"import,omitempty"`
}
type splitResult struct {
	Count    int              `json:"count"`
	Records  []map[string]any `json:"records"`
	Files    []string         `json:"files,omitempty"`
	Imported []string         `json:"imported,omitempty"`
	Notice   string           `json:"notice"`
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
		return okEnvelope(registration{SchemaVersion: 1, Metadata: metadata{Name: pluginName, Version: pluginVersion, Author: "JemmyIndex", GitHubRepository: "https://github.com/JemmyIndex/cpa-credential-splitter", ConfigFields: []any{}}, Capabilities: capabilities{ManagementAPI: true}})
	case "management.register":
		return okEnvelope(managementRegistration{Resources: []managementResource{{Path: resourcePath, Menu: "Credential Import", Description: "Extracts JSON credentials from mixed text and optionally imports them into CPA's local auth directory."}}})
	case "management.handle":
		return handleManagement(request)
	default:
		return errorEnvelope("unknown_method", "unknown method: "+method), nil
	}
}

func handleManagement(raw []byte) ([]byte, error) {
	var req managementRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("decode management request: %w", err)
		}
	}
	input, err := requestOptions(req)
	if err != nil {
		return okEnvelope(jsonResponse(http.StatusBadRequest, map[string]any{"error": err.Error()}))
	}
	if strings.TrimSpace(input.Text) == "" {
		return okEnvelope(htmlResponse(http.StatusOK, usagePage()))
	}
	records, err := credentials.ParseSections(input.Text)
	if err != nil {
		return okEnvelope(jsonResponse(http.StatusBadRequest, map[string]any{"error": err.Error()}))
	}
	result := splitResult{Count: len(records), Records: credentials.Summary(records), Notice: "Credentials are imported only when import=true. No external upload is performed."}
	if input.WriteFiles {
		if strings.TrimSpace(input.OutputDir) == "" {
			return okEnvelope(jsonResponse(http.StatusBadRequest, map[string]any{"error": "output_dir is required when write_files=true"}))
		}
		files, err := writeRedactedFiles(input.OutputDir, records)
		if err != nil {
			return okEnvelope(jsonResponse(http.StatusBadRequest, map[string]any{"error": err.Error()}))
		}
		result.Files = files
	}
	if input.Import {
		imported, err := importRecords(records)
		if err != nil {
			return okEnvelope(jsonResponse(http.StatusBadRequest, map[string]any{"error": err.Error()}))
		}
		result.Imported = imported
	}
	return okEnvelope(jsonResponse(http.StatusOK, result))
}

func requestOptions(req managementRequest) (splitRequest, error) {
	var input splitRequest
	if len(req.Body) > 0 {
		if err := json.Unmarshal(req.Body, &input); err != nil {
			return input, fmt.Errorf("body must be JSON with a text field")
		}
	}
	if req.Query != nil {
		if input.Text == "" {
			input.Text = req.Query.Get("text")
		}
		if input.OutputDir == "" {
			input.OutputDir = req.Query.Get("output_dir")
		}
		if raw := strings.TrimSpace(req.Query.Get("write_files")); raw != "" {
			input.WriteFiles = strings.EqualFold(raw, "true") || raw == "1"
		}
		if raw := strings.TrimSpace(req.Query.Get("import")); raw != "" {
			input.Import = strings.EqualFold(raw, "true") || raw == "1"
		}
	}
	return input, nil
}

type hostAuthSaveRequest struct {
	Name string          `json:"name"`
	JSON json.RawMessage `json:"json"`
}

func importRecords(records []credentials.Record) ([]string, error) {
	imported := make([]string, 0, len(records))
	for _, record := range records {
		raw, err := credentials.Marshal(record)
		if err != nil {
			return nil, fmt.Errorf("marshal section %d: %w", record.Index, err)
		}
		result, err := callHost("host.auth.save", hostAuthSaveRequest{Name: record.Name, JSON: raw})
		if err != nil {
			return nil, fmt.Errorf("import section %d: %w", record.Index, err)
		}
		var saved struct {
			Name string `json:"name"`
		}
		if len(result) > 0 {
			_ = json.Unmarshal(result, &saved)
		}
		if saved.Name != "" {
			imported = append(imported, saved.Name)
		} else {
			imported = append(imported, record.Name)
		}
	}
	return imported, nil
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

func writeRedactedFiles(dir string, records []credentials.Record) ([]string, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("output directory is empty")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create output directory: %w", err)
	}
	files := make([]string, 0, len(records))
	for _, record := range records {
		data, err := credentials.MarshalRedacted(record)
		if err != nil {
			return nil, fmt.Errorf("redact section %d: %w", record.Index, err)
		}
		path := filepath.Join(dir, strings.TrimSuffix(record.Name, ".json")+".redacted.json")
		if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
			return nil, fmt.Errorf("write section %d: %w", record.Index, err)
		}
		files = append(files, path)
	}
	return files, nil
}

func jsonResponse(status int, value any) managementResponse {
	raw, _ := json.Marshal(value)
	return managementResponse{StatusCode: status, Headers: http.Header{"content-type": []string{"application/json; charset=utf-8"}}, Body: raw}
}

func htmlResponse(status int, body []byte) managementResponse {
	return managementResponse{StatusCode: status, Headers: http.Header{"content-type": []string{"text/html; charset=utf-8"}}, Body: body}
}

func usagePage() []byte {
	return []byte("<!doctype html><meta charset=utf-8><title>CPA Credential Importer</title><h1>CPA Credential Importer</h1><p>POST JSON with a <code>text</code> field. The text may contain JSON objects, object arrays, code fences, labels, or surrounding log text.</p><p>Set <code>import=true</code> to save extracted objects through CPA's local auth callback. Set <code>write_files=true</code> for redacted previews.</p>")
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
