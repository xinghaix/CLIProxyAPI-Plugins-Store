package main

import (
	"bytes"
	"encoding/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"testing"
)

func TestScopedReplay(t *testing.T) {
	reset("abc", "m")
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
