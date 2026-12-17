package main

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func callPluginJSON(t *testing.T, method string, x any) []byte {
	t.Helper()
	raw, _ := json.Marshal(x)
	res, err := handleMethod(method, raw)
	var e envelope
	var out pluginapi.PayloadResponse
	if err != nil || json.Unmarshal(res, &e) != nil || !e.OK || json.Unmarshal(e.Result, &out) != nil {
		t.Fatalf("%s failed: err=%v res=%s", method, err, string(res))
	}
	return out.Body
}

func TestTranslatedReplay(t *testing.T) { synctest.Test(t, translatedReplay) }
func translatedReplay(t *testing.T) {
	configureTest(t, `rules: [{auth-indexes: [abc],models: ['*']}]`)
	r := pluginapi.RequestInterceptRequest{
		ToFormat:     "claude",
		SourceFormat: "openai",
		Model:        "m",
		Metadata:     map[string]any{"selected_auth_index": "abc"},
		Body:         []byte(`{"tools":[{"type":"function","function":{"name":"f","description":"desc"}}],"messages":[{"role":"user","content":"go"}]}`),
	}
	turn := func(id, scope, history string) ([]byte, []byte) {
		t.Helper()
		r.RequestID = id
		r.CallerScope = scope
		src := after(r)
		if len(src) == 0 {
			t.Fatal("no bridge after auth")
		}
		var req struct {
			Tools []struct{ Function struct{ Description string } }
		}
		if err := json.Unmarshal(src, &req); err != nil || len(req.Tools) != 1 {
			t.Fatalf("invalid bridged tools: %v", err)
		}
		desc, _ := json.Marshal(req.Tools[0].Function.Description)
		body := []byte(`{"tools":[{"name":"f","description":` + string(desc) + `}],"messages":[{"role":"user","content":"go"}` + history + `]}`)
		// Exercise repeated normalization (baseline + working translation): ticket must be stripped both times.
		first := callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{FromFormat: "openai", ToFormat: "claude", Model: "m", Body: body})
		out := callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{FromFormat: "openai", ToFormat: "claude", Model: "m", Body: body})
		for _, payload := range [][]byte{first, out} {
			if bytes.Contains(payload, []byte("[rsc:")) || !bytes.Contains(payload, []byte(`"description":"desc"`)) {
				t.Fatalf("ticket leaked or description changed: %s", payload)
			}
		}
		return src, out
	}
	a, _ := turn("a", "one", "")
	b, _ := turn("b", "two", "")
	time.Sleep(122 * time.Second) // Simulated CPA response latency.
	if bytes.Equal(a, b) {
		t.Fatal("colliding requests")
	}
	for _, x := range []struct {
		src []byte
		sig string
	}{{b, "second"}, {a, "first"}} {
		callPluginJSON(t, pluginabi.MethodResponseNormalizeBefore, pluginapi.ResponseTransformRequest{
			FromFormat:      "claude",
			ToFormat:        "openai",
			Model:           "m",
			OriginalRequest: x.src,
			Body:            []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"` + strings.Repeat("p", 300<<10) + `","signature":"` + x.sig + `"},{"type":"tool_use","id":"t1","name":"f","input":{}}]}`),
		})
	}
	time.Sleep(10 * time.Minute)
	const history = `,{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"OK"}]}`
	for scope, sig := range map[string]string{"one": "first", "two": "second", "other": ""} {
		_, out := turn("next"+scope, scope, history)
		if bytes.Contains(out, []byte(`"signature"`)) != (sig != "") || !bytes.Contains(out, []byte(sig)) {
			t.Fatalf("unexpected signature for scope %s", scope)
		}
	}
}

func TestTranslatedGeminiSnakeCaseAndResponsesMutatedOriginal(t *testing.T) {
	configureTest(t, `rules: [{auth-indexes: [abc],models: ['*']}]`)

	// 1. Gemini snake_case function_declarations + aggregated SSE in non-streaming translate.
	gReq := pluginapi.RequestInterceptRequest{
		RequestID:    "g1",
		CallerScope:  "gem",
		ToFormat:     "claude",
		SourceFormat: "gemini",
		Model:        "m",
		Stream:       false,
		Metadata:     map[string]any{"selected_auth_index": "abc"},
		Body:         []byte(`{"tools":[{"google_search":{}},{"function_declarations":[{"name":"f"}]}],"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
	}
	src := after(gReq)
	if len(src) == 0 || !bytes.Contains(src, []byte("[rsc:")) {
		t.Fatalf("expected gemini bridge ticket, got %s", src)
	}
	var parsed struct {
		Tools []struct {
			FunctionDeclarations []struct{ Description string } `json:"function_declarations"`
		}
	}
	if err := json.Unmarshal(src, &parsed); err != nil || len(parsed.Tools) != 2 || len(parsed.Tools[1].FunctionDeclarations) != 1 {
		t.Fatalf("invalid translated tools: %v", err)
	}
	desc, _ := json.Marshal(parsed.Tools[1].FunctionDeclarations[0].Description)
	out := callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
		FromFormat: "gemini",
		ToFormat:   "claude",
		Model:      "m",
		Body:       []byte(`{"tools":[{"name":"f","description":` + string(desc) + `}],"messages":[{"role":"user","content":"hi"}]}`),
	})
	if !bytes.Contains(out, []byte(`"name":"f"`)) || bytes.Contains(out, []byte("[rsc:")) || bytes.Contains(out, []byte(`"description"`)) {
		t.Fatalf("expected missing description restored cleanly, got %s", out)
	}
	sse := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start"}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"gem-sig"}}`,
		`data: {"type":"content_block_stop","index":0}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"c1","name":"f","input":{}}}`,
		`data: {"type":"content_block_stop","index":1}`,
		`data: {"type":"message_stop"}`,
	}, "\r\n")
	callPluginJSON(t, pluginabi.MethodResponseNormalizeBefore, pluginapi.ResponseTransformRequest{
		FromFormat:      "claude",
		ToFormat:        "gemini",
		Model:           "m",
		Stream:          false,
		OriginalRequest: src,
		Body:            []byte(sse),
	})
	gReq.RequestID = "g2"
	src2 := after(gReq)
	if err := json.Unmarshal(src2, &parsed); err != nil || len(parsed.Tools) != 2 || len(parsed.Tools[1].FunctionDeclarations) != 1 {
		t.Fatalf("invalid translated tools: %v", err)
	}
	desc2, _ := json.Marshal(parsed.Tools[1].FunctionDeclarations[0].Description)
	out2 := callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
		FromFormat: "gemini",
		ToFormat:   "claude",
		Model:      "m",
		Body:       []byte(`{"tools":[{"name":"f","description":` + string(desc2) + `}],"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"ok"}]}]}`),
	})
	if !bytes.Contains(out2, []byte(`"signature":"gem-sig"`)) {
		t.Fatalf("expected restored gemini signature, got %s", out2)
	}

	// 2. Responses with web_search + defer_loading skipped, and OriginalRequest modified before observe.
	rReq := pluginapi.RequestInterceptRequest{
		RequestID:    "r1",
		CallerScope:  "resp",
		ToFormat:     "claude",
		SourceFormat: "openai-response",
		Model:        "m",
		Stream:       true,
		Metadata:     map[string]any{"selected_auth_index": "abc"},
		Body:         []byte(`{"tools":[{"type":"web_search"},{"type":"function","name":"skip","defer_loading":true,"description":"d"},{"type":"function","name":"real","description":"ok"}],"input":[{"role":"user","content":"go"}]}`),
	}
	rSrc := after(rReq)
	if len(rSrc) == 0 || !bytes.Contains(rSrc, []byte(`"description":"ok[rsc:`)) || bytes.Contains(rSrc, []byte(`"description":"d[rsc:`)) {
		t.Fatalf("expected ticket on non-deferred function tool, got %s", rSrc)
	}
	var rParsed struct {
		Tools []struct{ Description string }
	}
	if err := json.Unmarshal(rSrc, &rParsed); err != nil || len(rParsed.Tools) != 3 {
		t.Fatalf("invalid translated tools: %v", err)
	}
	rDesc, _ := json.Marshal(rParsed.Tools[2].Description)
	_ = callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
		FromFormat: "openai-response",
		ToFormat:   "claude",
		Model:      "m",
		Stream:     true,
		Body:       []byte(`{"tools":[{"name":"real","description":` + string(rDesc) + `}],"messages":[{"role":"user","content":"go"}]}`),
	})
	// Simulate StripResponsesToolSearch mutating OriginalRequest bytes while keeping tool description intact.
	mutatedOrig := bytes.Replace(rSrc, []byte(`{"type":"web_search"},`), nil, 1)
	for _, line := range strings.Split(sse, "\r\n") {
		callPluginJSON(t, pluginabi.MethodResponseNormalizeBefore, pluginapi.ResponseTransformRequest{
			FromFormat:      "claude",
			ToFormat:        "openai-response",
			Model:           "m",
			Stream:          true,
			OriginalRequest: mutatedOrig,
			Body:            []byte(line),
		})
	}
	rReq.RequestID = "r2"
	rSrc2 := after(rReq)
	if err := json.Unmarshal(rSrc2, &rParsed); err != nil || len(rParsed.Tools) != 3 {
		t.Fatalf("invalid translated tools: %v", err)
	}
	rDesc2, _ := json.Marshal(rParsed.Tools[2].Description)
	rOut2 := callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
		FromFormat: "openai-response",
		ToFormat:   "claude",
		Model:      "m",
		Stream:     true,
		Body:       []byte(`{"tools":[{"name":"real","description":` + string(rDesc2) + `}],"messages":[{"role":"user","content":"go"},{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"ok"}]}]}`),
	})
	if !bytes.Contains(rOut2, []byte(`"signature":"gem-sig"`)) {
		t.Fatalf("expected restored signature despite OriginalRequest rewrite, got %s", rOut2)
	}
}

func TestAllowedToolsCountTokensAndSplitDiagnostics(t *testing.T) {
	var out bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(prev)

	configureTest(t, "diagnostics: true\nrules: [{auth-indexes: [abc],models: ['*']}]")

	// allowed_tools must skip disallowed first tool and tag allowed second tool.
	allowedReq := pluginapi.RequestInterceptRequest{
		RequestID:    "a1",
		CallerScope:  "c",
		ToFormat:     "claude",
		SourceFormat: "openai",
		Model:        "m",
		Metadata:     map[string]any{"selected_auth_index": "abc"},
		Body:         []byte(`{"tool_choice":{"type":"allowed_tools","tools":[{"type":"function","function":{"name":"keep"}}]},"tools":[{"type":"function","function":{"name":"keep","defer_loading":true}},{"type":"function","function":{"name":"drop","description":"d1"}},{"type":"function","function":{"name":"keep","description":"d2"}}],"messages":[{"role":"user","content":"go"}]}`),
	}
	bridged := after(allowedReq)
	if !bytes.Contains(bridged, []byte(`"description":"d1"`)) || !bytes.Contains(bridged, []byte(`"description":"d2[rsc:`)) {
		t.Fatalf("allowed_tools tagged wrong tool: %s", bridged)
	}

	// CPA appends instructions to custom apply_patch descriptions, burying a suffix ticket.
	resp := allowedReq
	resp.SourceFormat = "openai-response"
	resp.Body = []byte(`{"tools":[{"type":"custom","name":"apply_patch","description":"patch"},{"type":"function","name":"lookup","description":"lookup"}]}`)
	if got := after(resp); !bytes.Contains(got, []byte(`"description":"patch"`)) || !bytes.Contains(got, []byte(`"description":"lookup[rsc:`)) {
		t.Fatalf("unsafe ticket carrier: %s", got)
	}

	// A reload between baseline and working translation must not leak the ticket.
	resp.Body = []byte(`{"tools":[{"type":"function","name":"lookup","description":null}]}`)
	ticketed := after(resp)
	configureTest(t, "diagnostics: true\nrules: [{auth-indexes: [abc],models: ['*']}]")
	if clean := normalize(pluginapi.RequestTransformRequest{FromFormat: resp.SourceFormat, ToFormat: "claude", Body: ticketed}); !bytes.Contains(clean, []byte(`"name":"lookup"`)) || bytes.Contains(clean, []byte(`"description"`)) || bytes.Contains(clean, []byte("[rsc:")) {
		t.Fatal("ticket cleanup lost on reload")
	}

	// count_tokens must be ignored without injecting a ticket.
	ctReq := allowedReq
	ctReq.RequestID = "ct"
	ctReq.Metadata = map[string]any{"selected_auth_index": "abc", "_count_tokens_operation": true}
	if res := after(ctReq); len(res) != 0 {
		t.Fatalf("count_tokens modified: %s", res)
	}

	// Split ineligible reasons (only emitted when a configured rule matches).
	matchedMeta := map[string]any{"selected_auth_index": "abc"}
	cases := []struct {
		want string
		req  pluginapi.RequestInterceptRequest
	}{
		{"ineligible_count_tokens", ctReq},
		{"ineligible_target_format", pluginapi.RequestInterceptRequest{RequestID: "1", CallerScope: "c", Model: "m", ToFormat: "openai", Metadata: matchedMeta, Body: []byte(`{}`)}},
		{"ineligible_request_id", pluginapi.RequestInterceptRequest{CallerScope: "c", Model: "m", ToFormat: "claude", Metadata: matchedMeta, Body: []byte(`{}`)}},
		{"ineligible_caller_scope", pluginapi.RequestInterceptRequest{RequestID: "2", Model: "m", ToFormat: "claude", Metadata: matchedMeta, Body: []byte(`{}`)}},
		{"ineligible_body_size", pluginapi.RequestInterceptRequest{RequestID: "3", CallerScope: "c", Model: "m", ToFormat: "claude", Metadata: matchedMeta, Body: bytes.Repeat([]byte("a"), 4<<20+1)}},
	}
	for _, tc := range cases {
		out.Reset()
		after(tc.req)
		if !bytes.Contains(out.Bytes(), []byte("event="+tc.want)) {
			t.Fatalf("want event=%s, got %q", tc.want, out.String())
		}
	}

	// Unmatched non-Claude channels (e.g. Codex/Gemini/OpenAI) and unmatched
	// count_tokens probes must skip quietly without emitting events or counters,
	// while still cleaning any stale in-flight attempt for the same RequestID.
	_ = callManagement(t, "POST", "/v0/management/plugins/relay-signature-compat/diagnostics/reset")
	after(pluginapi.RequestInterceptRequest{
		RequestID: "stale-id", CallerScope: "c", Model: "m",
		SourceFormat: "claude", ToFormat: "claude", Stream: true,
		Metadata: matchedMeta, Body: []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
	})
	_ = callManagement(t, "POST", "/v0/management/plugins/relay-signature-compat/diagnostics/reset")
	out.Reset()
	for _, quietReq := range []pluginapi.RequestInterceptRequest{
		{RequestID: "stale-id", CallerScope: "c", Model: "gpt-6-luna", ToFormat: "codex", Metadata: map[string]any{"selected_auth_index": "codex-1"}, Body: []byte(`{}`)},
		{RequestID: "q2", CallerScope: "c", Model: "gpt-5", ToFormat: "openai", Metadata: map[string]any{"selected_auth_index": "openai-1"}, Body: []byte(`{}`)},
		{RequestID: "q3", CallerScope: "c", Model: "claude-sonnet-4-5", ToFormat: "claude", Metadata: map[string]any{"selected_auth_index": "other-claude", "_count_tokens_operation": true}, Body: []byte(`{}`)},
	} {
		if res := after(quietReq); len(res) != 0 {
			t.Fatalf("quiet skip returned body: %s", res)
		}
	}
	if out.Len() != 0 {
		t.Fatalf("expected silent skip for unmatched non-Claude/count_tokens requests, got %q", out.String())
	}
	mu.Lock()
	quietCounts := len(eventCounts)
	quietEvents := len(snapshotRecentEventsLocked())
	staleActive := active["stale-id"] != nil
	mu.Unlock()
	if quietCounts != 0 || quietEvents != 0 {
		t.Fatalf("unmatched non-Claude traffic polluted diagnostics: counts=%d events=%d", quietCounts, quietEvents)
	}
	if staleActive {
		t.Fatal("quiet skip must still clear stale in-flight attempt for retried RequestID")
	}

	// Unmatched Claude traffic still reports rule_miss for troubleshooting.
	out.Reset()
	after(pluginapi.RequestInterceptRequest{
		RequestID: "miss-claude", CallerScope: "c", Model: "claude-sonnet-4-5",
		SourceFormat: "claude", ToFormat: "claude",
		Metadata: map[string]any{"selected_auth_index": "other-claude"}, Body: []byte(`{}`),
	})
	if !bytes.Contains(out.Bytes(), []byte("event=rule_miss")) {
		t.Fatalf("expected rule_miss for unmatched claude request, got %q", out.String())
	}
}
