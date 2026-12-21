package main

import (
	"bytes"
	"encoding/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"log"
	"testing"
	"testing/synctest"
	"time"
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
		x.Body = bytes.Replace(x.Body, []byte(`"input":{}`), []byte(`"input":{"mut":1}`), 1)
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
func init() {
	// Keep existing unit and synctest suites isolated from host cache directories;
	// persistence tests set explicit provenance-file paths or restore defaultProvenancePathFn.
	defaultProvenancePathFn = func() (string, error) { return "", nil }
}

func configureTest(t *testing.T, config string) {
	t.Helper()
	raw, _ := json.Marshal(lifecycleRequest{SchemaVersion: pluginabi.SchemaVersion, ConfigYAML: []byte(config)})
	if _, err := handleMethod(pluginabi.MethodPluginRegister, raw); err != nil {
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
	for _, cfg := range []string{`capture-timeout: -1s`, `cache-ttl: 0s`, `max-response-kib: 8193`, `max-response-kib: 1.5`, `rules: [{auth-indexes: ['*'], models: [x]}]`, `rules: [{auth-indexes: [a], models: ['']}]`, `rules: [{auth-indexes: [a]}]`, `rules: [{models: ['*']}]`, `{auth-index: a, model: m, rules: [{auth-indexes: [a], models: ['*']}]}`, `rules: [{auth-indexes: a, models: x}]`} {
		raw, _ := json.Marshal(lifecycleRequest{SchemaVersion: pluginabi.SchemaVersion, ConfigYAML: []byte(cfg)})
		if _, err := handleMethod(pluginabi.MethodPluginReconfigure, raw); err == nil {
			t.Errorf("accepted %s", cfg)
		}
	}
}
func TestProtocolAndReload(t *testing.T) {
	configureTest(t, `rules: [{auth-indexes: [a],models: ['*']}]`)
	r := pluginapi.RequestInterceptRequest{RequestID: "scope", Metadata: map[string]any{"selected_auth_index": "a"}, CallerScope: "user", Model: "m", SourceFormat: "claude", ToFormat: "claude", Stream: true, Body: []byte(`{"messages":[]}`)}
	for _, change := range []func(*pluginapi.RequestInterceptRequest){func(q *pluginapi.RequestInterceptRequest) { q.ToFormat = "codex" }, func(q *pluginapi.RequestInterceptRequest) { q.SourceFormat = "openai" }, func(q *pluginapi.RequestInterceptRequest) { q.CallerScope = "" }} {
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
func TestToolReplay(t *testing.T) {
	const signed = `{"type":"thinking","thinking":"private","signature":"fixture"}`
	const one = `{"type":"tool_use","id":"a","name":"f","input":{"n":1}}`
	const responseOne = `{"type":"tool_use","id":"a","name":"f","input":{"n":1},"caller":{"type":"direct"}}`
	const two = `{"type":"tool_use","id":"b","name":"f","input":{"n":2}}`
	const results = `{"type":"tool_result","tool_use_id":"b"},{"type":"tool_result","tool_use_id":"a"}`
	for _, stream := range []bool{true, false} {
		t.Run(map[bool]string{true: "stream", false: "json"}[stream], func(t *testing.T) {
			configureTest(t, `rules: [{auth-indexes: [api], models: ['*']}]`)
			r := pluginapi.RequestInterceptRequest{RequestID: "first", Metadata: map[string]any{"selected_auth_index": "api"}, CallerScope: "user", Model: "m", SourceFormat: "claude", ToFormat: "claude", Stream: stream, Body: []byte(`{"messages":[{"role":"user","content":"go"}]}`)}
			after(r)
			if stream {
				chunk("first", []byte("data: {\"type\":\"message_start\"}\n\n"))
				for i, b := range []string{signed, responseOne, two} {
					var block obj
					decode([]byte(b), &block)
					args := block["input"]
					if args != nil {
						block["input"] = obj{}
					}
					emit := func(e obj) {
						e["index"] = i
						data, _ := json.Marshal(e)
						chunk("first", []byte("data: "+string(data)+"\n\n"))
					}
					emit(obj{"type": "content_block_start", "content_block": block})
					if args != nil {
						raw, _ := json.Marshal(args)
						emit(obj{"type": "content_block_delta", "delta": obj{"type": "input_json_delta", "partial_json": string(raw)}})
					}
					emit(obj{"type": "content_block_stop"})
				}
				chunk("first", []byte("event: message_stop\ndata: {\"type\":\"message_"))
				chunk("first", []byte("stop\"}\n\n"))
			} else {
				raw, _ := json.Marshal(pluginapi.ResponseInterceptRequest{RequestID: "first", Kind: "execution", StatusCode: 200, Body: []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[` + signed + `,` + responseOne + `,` + two + `]}`)})
				reply, err := handleMethod(pluginabi.MethodResponseInterceptAfter, raw)
				if err != nil || !bytes.Contains(reply, []byte(`"ok":true`)) {
					t.Fatal("response hook unavailable")
				}
			}
			r.RequestID = "second"
			r.Body = []byte(`{"messages":[{"role":"user","content":"go"},{"role":"assistant","content":[` + one + `,` + two + `]},{"role":"user","content":[` + results + `]}]}`)
			for _, bad := range [][]byte{bytes.Replace(r.Body, []byte(results), []byte(`{"type":"tool_result","tool_use_id":"b"}`), 1), bytes.Replace(r.Body, []byte(`"n":1`), []byte(`"n":3`), 1), bytes.Replace(r.Body, []byte(`"messages"`), []byte(`"metadata":{"user_id":"different"},"messages"`), 1)} {
				q := r
				q.Body = bad
				if len(after(q)) != 0 {
					t.Error("unsafe replay")
				}
			}
			if !bytes.Contains(after(r), []byte(`"signature":"fixture"`)) {
				t.Fatal("missing parallel replay")
			}
			r.Body = bytes.Replace(r.Body, []byte(`"id":"b"`), []byte(`"cache_control":{"type":"ephemeral"},"id":"b"`), 1)
			if !bytes.Contains(after(r), []byte(`"signature":"fixture"`)) {
				t.Error("cache marker prevented replay")
			}
		})
	}
}
func TestCaptureLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		defer log.SetOutput(log.Writer())
		log.SetOutput(&out)
		const base = "diagnostics: true\nauth-index: abc\nmodel: m\n"
		r := pluginapi.RequestInterceptRequest{RequestID: "a", CallerScope: "u", Model: "m", Metadata: map[string]any{"selected_auth_index": "abc"}, SourceFormat: "claude", ToFormat: "claude", Body: []byte(`{"messages":[]}`)}
		msg := []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"private","signature":"secret"},{"type":"tool_use","name":"f","id":"t","input":{}}]}`)
		want := func(event string) {
			t.Helper()
			if !bytes.Contains(out.Bytes(), []byte("event="+event+"\n")) || bytes.Contains(out.Bytes(), []byte("secret")) {
				t.Errorf("want %s: %s", event, out.String())
			}
			out.Reset()
		}
		configureTest(t, base)
		after(r)
		capture("a", append(msg, bytes.Repeat([]byte(" "), (2<<20)-len(msg))...), false)
		want("captured")
		time.Sleep(29 * time.Minute)
		after(r)
		if len(saved) != 1 {
			t.Error("early eviction")
		}
		time.Sleep(time.Minute)
		after(r)
		want("cache_expired")
		configureTest(t, base+"capture-timeout: 3s\ncache-ttl: 5s\nmax-response-kib: 1\n")
		after(r)
		time.Sleep(3 * time.Second)
		capture("a", msg, false)
		want("capture_timeout")
		after(r)
		time.Sleep(4 * time.Second)
		r.RequestID = "b"
		after(r)
		want("capture_expired")
		capture("b", msg, false)
		want("captured")
		time.Sleep(6 * time.Second)
		after(r)
		want("cache_expired")
		r.Stream = true
		after(r)
		chunk("b", make([]byte, 1024))
		if active["b"] == nil {
			t.Fatal("exact limit rejected")
		}
		chunk("b", []byte("x"))
		want("capture_oversize")
	})
}

func TestRetainedBudgets(t *testing.T) {
	var out bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&out)
	configureTest(t, "diagnostics: true\nauth-index: abc\nmodel: m\nmax-response-kib: 4096")
	r := pluginapi.RequestInterceptRequest{CallerScope: "u", Model: "m", Metadata: map[string]any{"selected_auth_index": "abc"}, SourceFormat: "claude", ToFormat: "claude", Body: []byte(`{"messages":[]}`)}
	pad := bytes.Repeat([]byte("p"), 2<<20)
	msg := append([]byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"`), pad...)
	msg = append(msg, `","signature":"x"},{"type":"tool_use","name":"f","id":"t","input":{}}]}`...)
	for i := range 16 {
		r.RequestID = string(rune('a' + i))
		r.CallerScope = r.RequestID
		after(r)
		capture(r.RequestID, msg, false)
	}
	if len(saved) != 15 || !bytes.Contains(out.Bytes(), []byte("event=cache_evicted")) {
		t.Error("missing 32 MiB cache LRU bound")
	}
	r.Stream = true
	for i := range 9 {
		r.RequestID = string(rune('a' + i))
		after(r)
		chunk(r.RequestID, pad)
		chunk(r.RequestID, pad)
	}
	if len(active) != 8 || !bytes.Contains(out.Bytes(), []byte("event=capture_budget")) {
		t.Error("missing 32 MiB stream bound")
	}
	configureTest(t, "{}")
}
func TestDiagnostics(t *testing.T) {
	var out bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(prev)
	r := pluginapi.RequestInterceptRequest{RequestID: "secret", CallerScope: "secret", SourceFormat: "claude", ToFormat: "claude", Model: "secret", Metadata: map[string]any{"selected_auth_index": "secret"}, Body: []byte(`{"messages":[]}`)}
	const config = `rules: [{auth-indexes: [secret],models: ['*']}]`
	configureTest(t, config)
	after(r)
	if out.Len() != 0 {
		t.Fatal("default must be quiet")
	}
	configureTest(t, "diagnostics: true\n"+config)
	after(r)
	if !bytes.Contains(out.Bytes(), []byte("rule_hit")) || bytes.Contains(out.Bytes(), []byte("secret")) {
		t.Fatal("missing or unsafe log")
	}
}
