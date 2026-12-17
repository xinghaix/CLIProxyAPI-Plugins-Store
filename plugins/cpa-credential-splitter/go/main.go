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
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"cpa-credential-splitter/internal/credentials"
)

const (
	pluginName   = "cpa-credential-splitter"
	resourcePath = "/split"
	actionPath   = "/cpa-credential-splitter/split"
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
	Method  string      `json:"Method"`
	Path    string      `json:"Path"`
	Headers http.Header `json:"Headers"`

	Body []byte `json:"Body"`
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
		return okEnvelope(registration{SchemaVersion: 1, Metadata: metadata{Name: pluginName, Version: pluginVersion, Author: "JemmyIndex", GitHubRepository: "https://github.com/xinghaix/CLIProxyAPI-Plugins-Store", ConfigFields: []any{}}, Capabilities: capabilities{ManagementAPI: true}})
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

func handleManagement(raw []byte) ([]byte, error) {
	var req managementRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("decode management request: %w", err)
		}
	}
	// The unsigned resource route must never process input or write files.
	if req.Method == http.MethodGet {
		return okEnvelope(htmlResponse(http.StatusOK, usagePage()))
	}
	if req.Method != http.MethodPost || req.Path != "/v0/management"+actionPath {
		return okEnvelope(jsonResponse(http.StatusMethodNotAllowed, map[string]string{"error": "Invalid route"}))
	}
	var input splitRequest
	if json.Unmarshal(req.Body, &input) != nil || strings.TrimSpace(input.Text) == "" {
		return okEnvelope(jsonResponse(http.StatusBadRequest, map[string]string{"error": "请粘贴内容 / Paste content first."}))
	}
	records, err := credentials.ParseSections(input.Text)
	if err != nil {
		return okEnvelope(jsonResponse(http.StatusBadRequest, map[string]any{"error": err.Error()}))
	}
	if input.Import {
		// Repeated imports must not overwrite earlier batches.
		batch := rand.Text()
		for i := range records {
			records[i].Name = batch + "-" + records[i].Name
		}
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
			return nil, fmt.Errorf("第 %d 条保存失败 / Could not save record %d", record.Index, record.Index)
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
	return []byte(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>CPA Credential Importer</title>
<style>
:root{color-scheme:light dark;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif}
body{margin:0;padding:28px;background:#f7f8fa;color:#1f2937}
main{max-width:980px;margin:0 auto;background:#fff;border:1px solid #e5e7eb;border-radius:18px;padding:28px;box-shadow:0 12px 36px rgba(15,23,42,.08)}
h1{margin:0 0 8px;font-size:26px}p{color:#667085;line-height:1.6}
input,textarea{display:block;width:100%;min-height:360px;box-sizing:border-box;resize:vertical;border:1px solid #d0d5dd;border-radius:12px;padding:14px;background:#fcfcfd;color:inherit;font:13px/1.55 ui-monospace,SFMono-Regular,Consolas,monospace;outline:none}
input{min-height:0;margin:6px 0 16px;padding:10px 14px;max-width:440px}input:focus,textarea:focus{border-color:#2563eb;box-shadow:0 0 0 3px rgba(37,99,235,.15)}
.actions{display:flex;gap:10px;margin-top:16px;flex-wrap:wrap}.button{border:0;border-radius:999px;padding:10px 18px;font-weight:600;cursor:pointer}.button:disabled{opacity:.55;cursor:not-allowed}.preview{background:#eef2ff;color:#3730a3}.import{background:#2563eb;color:#fff}
pre{margin:18px 0 0;padding:14px;border-radius:12px;background:#101828;color:#d1e9ff;white-space:pre-wrap;overflow:auto;min-height:48px}.error{color:#b42318;background:#fef3f2;padding:10px 12px;border-radius:10px;margin-top:14px}.hint{font-size:13px}
@media (prefers-color-scheme:dark){body{background:#111827;color:#f9fafb}main{background:#1f2937;border-color:#374151}input,textarea{background:#111827;border-color:#4b5563}}
</style>
</head>
<body>
<main>
<h1>认证文件导入 / Credential Importer</h1>
<p>把包含认证 JSON 的文本粘贴到下面。支持日志、Markdown、代码块、连续 JSON、对象数组和“第1张”这类编号内容。</p>
<p class="hint">预览只解析不导入。点击导入后，凭证会保存到 CPA 本地认证目录。</p>
<label for="key">CPA 管理密钥 / Management key</label>
<input id="key" type="password" autocomplete="off" spellcheck="false">
<textarea aria-label="认证文本 / Credential text" autocomplete="off" id="input" spellcheck="false" placeholder="把认证内容粘贴到这里…&#10;Paste credential content here…"></textarea>
<div class="actions">
<button class="button preview" id="preview" type="button">预览拆分 / Preview</button>
<button class="button import" id="import" type="button">导入 CPA / Import to CPA</button>
</div>
<div id="error" class="error" hidden></div>
<pre id="result">等待输入 / Waiting for input.</pre>
</main>
<script>
const input=document.getElementById('input'), preview=document.getElementById('preview'), importer=document.getElementById('import'), result=document.getElementById('result'), error=document.getElementById('error');
const keyField=document.getElementById('key');
const resource='/v0/resource/plugins/cpa-credential-splitter/split';
const endpoint=location.pathname.slice(0,-resource.length)+'/v0/management/cpa-credential-splitter/split';
async function run(importMode){
  if(!location.pathname.endsWith(resource)){error.hidden=false;error.textContent='请从插件菜单打开 / Open from the plugin menu.';return;}
  if(!keyField.value.trim()){error.hidden=false;error.textContent='请输入 CPA 管理密钥 / Enter the CPA management key.';keyField.focus();return;}
  const text=input.value.trim();
  if(!text){error.hidden=false;error.textContent='请先粘贴内容 / Paste content first.';return;}
  error.hidden=true; input.disabled=keyField.disabled=preview.disabled=importer.disabled=true; result.textContent='处理中 / Processing…';
  try{
    const response=await fetch(endpoint,{method:'POST',mode:'same-origin',redirect:'error',cache:'no-store',
      headers:{'Content-Type':'application/json','Authorization':'Bearer '+keyField.value.trim()},
      body:JSON.stringify({text,import:importMode})});
    if(response.status===401||response.status===403) throw new Error('请检查管理密钥和权限 / Check your management key and permissions.');
    if(!response.headers.get('content-type')?.includes('application/json')) throw new Error('管理接口不可用 / Management API unavailable (HTTP '+response.status+')');
    const parsed=await response.json();
    if(!response.ok) throw new Error(parsed.error||('HTTP '+response.status));
    if(!Array.isArray(parsed.records)||(importMode&&!Array.isArray(parsed.imported))) throw new Error('无效响应 / Invalid response');
    result.textContent=importMode
      ? '已导入 / Imported: '+parsed.imported.length+'\n'+parsed.imported.join('\n')
      : '已拆分 / Found: '+parsed.count+'\n'+parsed.records.map(r=>r.index+'. '+r.keys.join(', ')).join('\n');
    if(importMode){input.value='';keyField.value='';}
  }catch(cause){error.hidden=false;error.textContent=cause instanceof Error?cause.message:String(cause);result.textContent='';}
  finally{input.disabled=keyField.disabled=preview.disabled=importer.disabled=false;}
}
preview.addEventListener('click',()=>run(false)); importer.addEventListener('click',()=>run(true));
</script>
</body>
</html>`)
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
