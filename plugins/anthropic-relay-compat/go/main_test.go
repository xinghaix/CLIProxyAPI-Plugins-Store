package main

import (
	"bytes"
	"encoding/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"testing"
)

func TestScopedReplay(t *testing.T) {
	configureTest(t, `rules: [{auth-indexes: [abc, other], models: [m, other]}]`)
	r := pluginapi.RequestInterceptRequest{RequestID: "a", SourceFormat: "claude", ToFormat: "claude", Stream: true, CallerScope: "client", Model: "m", Metadata: map[string]any{"selected_auth_index": "abc"}, Body: []byte(`{"messages":[{"role":"user","content":"go"}]}`)}
	after(r)
	for _, ev := range []string{`{"type":"message_start"}`, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"part"}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"fixture"}}`, `{"type":"content_block_stop","index":0}`, `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t1","name":"f","input":{}}}`, `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{}"}}`, `{"type":"content_block_stop","index":1}`, `{"type":"message_stop"}`} {
		chunk("a", []byte("data: "+ev+"\n\n"))
	}
	r.RequestID = "b"
	r.Body = []byte(`{"messages":[{"role":"user","content":"go"},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"OK"}]}]}`)
	for _, change := range []func(*pluginapi.RequestInterceptRequest){func(x *pluginapi.RequestInterceptRequest) { x.CallerScope = "other" }, func(x *pluginapi.RequestInterceptRequest) { x.Model = "other" }, func(x *pluginapi.RequestInterceptRequest) { x.Metadata = nil }, func(x *pluginapi.RequestInterceptRequest) {
		x.Metadata = map[string]any{"selected_auth_index": "other"}
	}, func(x *pluginapi.RequestInterceptRequest) {
		x.Body = bytes.Replace(x.Body, []byte(`"go"`), []byte(`"no"`), 1)
	}} {
		x := r
		change(&x)
		if len(after(x)) != 0 {
			t.Fatal("scope leak")
		}
	}
	b := after(r)
	if !json.Valid(b) || !bytes.Contains(b, []byte(`"signature":"fixture"`)) {
		t.Fatal("missing signed block")
	}
	r.Body = b
	if len(after(r)) != 0 {
		t.Fatal("duplicate")
	}
}
func configureTest(t *testing.T, config string) {
	t.Helper()
	raw, _ := json.Marshal(lifecycleRequest{SchemaVersion: pluginabi.SchemaVersion, ConfigYAML: []byte(config)})
	if _, err := handleMethod(pluginabi.MethodPluginReconfigure, raw); err != nil {
		t.Fatal(err)
	}
}
func TestRules(t *testing.T) {
	check := func(id, model string, want bool) {
		t.Helper()
		after(pluginapi.RequestInterceptRequest{RequestID: "test", Metadata: map[string]any{"selected_auth_index": id}, CallerScope: "c", Model: model, RequestedModel: "alias", SourceFormat: "claude", ToFormat: "claude", Stream: true, Body: []byte(`{"messages":[]}`)})
		if (active["test"] != nil) != want {
			t.Fatalf("%s %s want %v", id, model, want)
		}
	}
	configureTest(t, `rules:
 - auth-indexes: [api, oauth]
   models: [exact, 'claude-*', '*/foo.bar']
 - auth-indexes: [third]
   models: ['*']`)
	check("api", "exact", true)
	check("oauth", "claude-1", true)
	check("api", "a/foo.bar", true)
	check("api", "a/fooXbar", false)
	check("api", "alias", false)
	check("api", "else", false)
	check("third", "else", true)
	check("third", "", false)
	check("", "exact", false)
	check("unknown", "exact", false)
	configureTest(t, "auth-index: api\nmodel: exact")
	check("api", "exact", true)
	check("oauth", "exact", false)
	configureTest(t, "{}")
	check("api", "exact", false)
}
func TestRejectUnsafeRules(t *testing.T) {
	for _, cfg := range []string{`rules: [{auth-indexes: ['*'], models: [x]}]`, `rules: [{auth-indexes: [a], models: ['']}]`, `rules: [{auth-indexes: [a]}]`, `rules: [{models: ['*']}]`, `{auth-index: a, model: m, rules: [{auth-indexes: [a], models: ['*']}]}`, `rules: [{auth-indexes: a, models: x}]`} {
		raw, _ := json.Marshal(lifecycleRequest{SchemaVersion: pluginabi.SchemaVersion, ConfigYAML: []byte(cfg)})
		if _, err := handleMethod(pluginabi.MethodPluginReconfigure, raw); err == nil {
			t.Errorf("accepted %s", cfg)
		}
	}
}
func TestProtocolAndReload(t *testing.T) {
	configureTest(t, `rules: [{auth-indexes: [a],models: ['*']}]`)
	r := pluginapi.RequestInterceptRequest{RequestID: "scope", Metadata: map[string]any{"selected_auth_index": "a"}, CallerScope: "user", Model: "m", SourceFormat: "claude", ToFormat: "claude", Stream: true, Body: []byte(`{"messages":[]}`)}
	for _, change := range []func(*pluginapi.RequestInterceptRequest){func(q *pluginapi.RequestInterceptRequest) { q.ToFormat = "codex" }, func(q *pluginapi.RequestInterceptRequest) { q.SourceFormat = "openai" }, func(q *pluginapi.RequestInterceptRequest) { q.Stream = false }, func(q *pluginapi.RequestInterceptRequest) { q.CallerScope = "" }} {
		q := r
		change(&q)
		after(q)
		if active[q.RequestID] != nil {
			t.Fatal("unexpected capture")
		}
	}
	after(r)
	if active[r.RequestID] == nil {
		t.Fatal("missing capture")
	}
	configureTest(t, `rules: []`)
	if len(active) != 0 || len(saved) != 0 {
		t.Fatal("stale cache")
	}
}
