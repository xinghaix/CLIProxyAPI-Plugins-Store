package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestActiveLongSessionSlidingTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		prev := log.Writer()
		log.SetOutput(&out)
		defer log.SetOutput(prev)

		configureTest(t, "diagnostics: true\ncache-ttl: 10s\nrules: [{auth-indexes: [abc], models: ['*']}]")

		baseReq := pluginapi.RequestInterceptRequest{
			CallerScope:  "sk-long",
			Model:        "gemini-4-neon-cc-any",
			SourceFormat: "claude",
			ToFormat:     "claude",
			Metadata:     map[string]any{"selected_auth_index": "abc"},
		}

		// Turn 1 at t=0s: capture sig-1.
		r1 := baseReq
		r1.RequestID = "t1"
		r1.Body = []byte(`{"messages":[{"role":"user","content":"start"}]}`)
		after(r1)
		capture("t1", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"th1","signature":"sig-1"},{"type":"tool_use","id":"call_1","name":"mcp__edge_hunt__hybrid_tool_call","input":{"step":1}}]}`), false)

		// Turn 2 at t=4s: replay Turn 1 (hits sig-1 -> must refresh TTL to t=14s) and capture Turn 2.
		time.Sleep(4 * time.Second)
		r2 := baseReq
		r2.RequestID = "t2"
		r2.Body = []byte(`{"messages":[{"role":"user","content":"start"},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"mcp__edge_hunt__hybrid_tool_call","input":{"step":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok1"}]}]}`)
		if got := after(r2); !bytes.Contains(got, []byte(`"signature":"sig-1"`)) {
			t.Fatalf("t=4s: expected sig-1 restored, got %s", got)
		}
		capture("t2", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"th2","signature":"sig-2"},{"type":"tool_use","id":"call_2","name":"mcp__edge_hunt__hybrid_tool_call","input":{"step":2}}]}`), false)

		// Turn 3 at t=8s: replay Turn 1 + Turn 2 (refreshes both to t=18s) and capture Turn 3.
		time.Sleep(4 * time.Second)
		r3 := baseReq
		r3.RequestID = "t3"
		r3.Body = []byte(`{"messages":[{"role":"user","content":"start"},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"mcp__edge_hunt__hybrid_tool_call","input":{"step":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok1"}]},{"role":"assistant","content":[{"type":"tool_use","id":"call_2","name":"mcp__edge_hunt__hybrid_tool_call","input":{"step":2}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_2","content":"ok2"}]}]}`)
		got3 := after(r3)
		if !bytes.Contains(got3, []byte(`"signature":"sig-1"`)) || !bytes.Contains(got3, []byte(`"signature":"sig-2"`)) {
			t.Fatalf("t=8s: expected sig-1 and sig-2 restored, got %s", got3)
		}
		capture("t3", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"th3","signature":"sig-3"},{"type":"tool_use","id":"call_3","name":"mcp__edge_hunt__hybrid_tool_call","input":{"step":3}}]}`), false)

		// Turn 4 at t=12s (past initial 10s capture TTL, only 4s since Turn 1 was actively replayed!):
		// Active conversation MUST keep sig-1 alive instead of sweeping it as cache_expired.
		time.Sleep(4 * time.Second)
		out.Reset()
		r4 := baseReq
		r4.RequestID = "t4"
		r4.Body = []byte(`{"messages":[{"role":"user","content":"start"},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"mcp__edge_hunt__hybrid_tool_call","input":{"step":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok1"}]},{"role":"assistant","content":[{"type":"tool_use","id":"call_2","name":"mcp__edge_hunt__hybrid_tool_call","input":{"step":2}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_2","content":"ok2"}]},{"role":"assistant","content":[{"type":"tool_use","id":"call_3","name":"mcp__edge_hunt__hybrid_tool_call","input":{"step":3}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_3","content":"ok3"}]}]}`)
		got4 := after(r4)
		if !bytes.Contains(got4, []byte(`"signature":"sig-1"`)) || !bytes.Contains(got4, []byte(`"signature":"sig-2"`)) || !bytes.Contains(got4, []byte(`"signature":"sig-3"`)) {
			t.Fatalf("t=12s: active conversation lost signature past initial capture TTL (logs=%s): %s", out.String(), got4)
		}

		// Drifted Turn 5 at t=16s: byTurn fallback for sig-1 must ALSO have had its TTL refreshed!
		time.Sleep(4 * time.Second)
		r5 := baseReq
		r5.RequestID = "t5-drift"
		r5.Body = []byte(`{"system":"updated-system-prompt","messages":[{"role":"user","content":"compacted"},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"mcp__edge_hunt__hybrid_tool_call","input":{"step":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok1"}]}]}`)
		if got5 := after(r5); !bytes.Contains(got5, []byte(`"signature":"sig-1"`)) {
			t.Fatalf("t=16s: drifted byTurn fallback lost sig-1 after sliding TTL: %s", got5)
		}

		// Idle expiration must STILL work when no requests replay the entries for > cache-ttl.
		time.Sleep(11 * time.Second)
		rIdle := baseReq
		rIdle.RequestID = "t-idle"
		rIdle.Body = []byte(`{"messages":[{"role":"user","content":"idle-check"}]}`)
		after(rIdle)
		mu.Lock()
		savedLen, byTurnLen := len(saved), len(byTurn)
		mu.Unlock()
		if savedLen != 0 || byTurnLen != 0 {
			t.Fatalf("expected idle entries expired after 11s idle, got saved=%d byTurn=%d", savedLen, byTurnLen)
		}
	})
}

func TestSlidingTTLPreservesAmbiguityTombstoneLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		configureTest(t, "cache-ttl: 10s\nrules: [{auth-indexes: [abc], models: ['*']}]")
		captureTurn := func(reqID, userMsg, sig string) {
			r := pluginapi.RequestInterceptRequest{
				RequestID: reqID, CallerScope: "caller-amb", Model: "m",
				SourceFormat: "claude", ToFormat: "claude",
				Metadata: map[string]any{"selected_auth_index": "abc"},
				Body:     []byte(fmt.Sprintf(`{"messages":[{"role":"user","content":%q}]}`, userMsg)),
			}
			after(r)
			resp := fmt.Sprintf(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"th","signature":%q},{"type":"tool_use","id":"call_dup","name":"lookup","input":{"k":1}}]}`, sig)
			capture(reqID, []byte(resp), false)
		}

		// Two distinct prompts produce same visible tool_use -> byTurn[turnKey] becomes ambiguous.
		captureTurn("a1", "prompt-A", "sig-A")
		captureTurn("a2", "prompt-B", "sig-B")

		// Keep prompt-A alive via exact prefix hit past initial 10s TTL (at t=6s and t=12s).
		exactA := pluginapi.RequestInterceptRequest{
			RequestID: "hit-A1", CallerScope: "caller-amb", Model: "m",
			SourceFormat: "claude", ToFormat: "claude",
			Metadata: map[string]any{"selected_auth_index": "abc"},
			Body:     []byte(`{"messages":[{"role":"user","content":"prompt-A"},{"role":"assistant","content":[{"type":"tool_use","id":"call_dup","name":"lookup","input":{"k":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_dup","content":"ok"}]}]}`),
		}
		time.Sleep(6 * time.Second)
		if got := after(exactA); !bytes.Contains(got, []byte(`"signature":"sig-A"`)) {
			t.Fatalf("t=6s exact hit failed: %s", got)
		}
		time.Sleep(6 * time.Second)
		exactA.RequestID = "hit-A2"
		if got := after(exactA); !bytes.Contains(got, []byte(`"signature":"sig-A"`)) {
			t.Fatalf("t=12s exact hit failed after sliding TTL: %s", got)
		}

		// Even past the original 10s window, prompt-A is still live AND had a conflicting turnKey:
		// fallback must STILL remain ambiguous (never revive a live byTurn pointer).
		drifted := exactA
		drifted.RequestID = "drift-after-slide"
		drifted.Body = []byte(`{"system":"drifted","messages":[{"role":"user","content":"compacted"},{"role":"assistant","content":[{"type":"tool_use","id":"call_dup","name":"lookup","input":{"k":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_dup","content":"ok"}]}]}`)
		if got := after(drifted); len(got) != 0 {
			t.Fatalf("sliding TTL must not clear or outlive ambiguity tombstone: %s", got)
		}
	})
}

func TestWhitespaceOnlyAndSplitTextBlockRoundTrip(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [abc], models: ['*']}]")

	bridgeAndCapture := func(reqID string, sseLines []string) {
		t.Helper()
		r := pluginapi.RequestInterceptRequest{
			RequestID:    reqID,
			CallerScope:  "sk-ws",
			ToFormat:     "claude",
			SourceFormat: "openai",
			Model:        "gemini-4-neon-cc-any",
			Stream:       true,
			Metadata:     map[string]any{"selected_auth_index": "abc"},
			Body:         []byte(`{"tools":[{"type":"function","function":{"name":"mcp__edge_hunt__hybrid_tool_call","description":"hybrid"}}],"messages":[{"role":"user","content":"go"}]}`),
		}
		src := after(r)
		var p struct {
			Tools []struct{ Function struct{ Description string } }
		}
		if err := json.Unmarshal(src, &p); err != nil || len(p.Tools) != 1 {
			t.Fatalf("bad bridged payload: %v", err)
		}
		d, _ := json.Marshal(p.Tools[0].Function.Description)
		_ = callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
			FromFormat: "openai", ToFormat: "claude", Model: r.Model, Stream: true,
			Body: []byte(`{"tools":[{"name":"mcp__edge_hunt__hybrid_tool_call","description":` + string(d) + `}],"messages":[{"role":"user","content":"go"}]}`),
		})
		for _, line := range sseLines {
			callPluginJSON(t, pluginabi.MethodResponseNormalizeBefore, pluginapi.ResponseTransformRequest{
				FromFormat: "claude", ToFormat: "openai", Model: r.Model, Stream: true,
				OriginalRequest: src, Body: []byte(line),
			})
		}
	}

	replayOpenAI := func(reqID, assistantContentJSON, toolID string) []byte {
		t.Helper()
		r := pluginapi.RequestInterceptRequest{
			RequestID:    reqID,
			CallerScope:  "sk-ws",
			ToFormat:     "claude",
			SourceFormat: "openai",
			Model:        "gemini-4-neon-cc-any",
			Stream:       true,
			Metadata:     map[string]any{"selected_auth_index": "abc"},
			Body:         []byte(`{"tools":[{"type":"function","function":{"name":"mcp__edge_hunt__hybrid_tool_call","description":"hybrid"}}],"messages":[{"role":"user","content":"go"}]}`),
		}
		src := after(r)
		var p struct {
			Tools []struct{ Function struct{ Description string } }
		}
		if err := json.Unmarshal(src, &p); err != nil || len(p.Tools) != 1 {
			t.Fatalf("bad bridged payload: %v", err)
		}
		d, _ := json.Marshal(p.Tools[0].Function.Description)
		body := []byte(`{"tools":[{"name":"mcp__edge_hunt__hybrid_tool_call","description":` + string(d) + `}],"messages":[{"role":"user","content":"go"},{"role":"assistant","content":` + assistantContentJSON + `},{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + toolID + `","content":"done"}]}]}`)
		return callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
			FromFormat: "openai", ToFormat: "claude", Model: r.Model, Stream: true, Body: body,
		})
	}

	// Case 1: Upstream emits whitespace-only text block ("\n") before tool_use;
	// CPA's OpenAI->Claude translator drops whitespace-only text blocks on the next turn.
	bridgeAndCapture("ws-1", []string{
		`data: {"type":"message_start"}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-ws-newline"}}`,
		`data: {"type":"content_block_stop","index":0}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"\n"}}`,
		`data: {"type":"content_block_stop","index":1}`,
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_ws_1","name":"mcp__edge_hunt__hybrid_tool_call","input":{"q":"x"}}}`,
		`data: {"type":"content_block_stop","index":2}`,
		`data: {"type":"message_stop"}`,
	})
	got1 := replayOpenAI("ws-1-next", `[{"type":"tool_use","id":"call_ws_1","name":"mcp__edge_hunt__hybrid_tool_call","input":{"q":"x"}}]`, "call_ws_1")
	if !bytes.Contains(got1, []byte(`"signature":"sig-ws-newline"`)) {
		t.Fatalf("whitespace-only text block dropped by CPA translator broke replay: %s", got1)
	}

	// Case 2: Upstream emits consecutive text blocks (including a newline between words) merged by OpenAI Chat round-trip.
	bridgeAndCapture("split-1", []string{
		`data: {"type":"message_start"}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-split-text"}}`,
		`data: {"type":"content_block_stop","index":0}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Checking"}}`,
		`data: {"type":"content_block_stop","index":1}`,
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"\n"}}`,
		`data: {"type":"content_block_stop","index":2}`,
		`data: {"type":"content_block_start","index":3,"content_block":{"type":"text","text":""}}`,
		`data: {"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":"files."}}`,
		`data: {"type":"content_block_stop","index":3}`,
		`data: {"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"call_split_1","name":"mcp__edge_hunt__hybrid_tool_call","input":{"q":"y"}}}`,
		`data: {"type":"content_block_stop","index":4}`,
		`data: {"type":"message_stop"}`,
	})
	got2 := replayOpenAI("split-1-next", `[{"type":"text","text":"Checking\nfiles."},{"type":"tool_use","id":"call_split_1","name":"mcp__edge_hunt__hybrid_tool_call","input":{"q":"y"}}]`, "call_split_1")
	if !bytes.Contains(got2, []byte(`"signature":"sig-split-text"`)) {
		t.Fatalf("merged adjacent text blocks broke replay: %s", got2)
	}

	// Security check: mutated visible text must still fail closed (never restoring cached sig-split-text).
	gotTampered := replayOpenAI("split-1-tampered", `[{"type":"text","text":"Different text."},{"type":"tool_use","id":"call_split_1","name":"mcp__edge_hunt__hybrid_tool_call","input":{"q":"y"}}]`, "call_split_1")
	if bytes.Contains(gotTampered, []byte("sig-split-text")) {
		t.Fatalf("tampered visible text must not restore cached signature: %s", gotTampered)
	}
}

func TestSignatureOnlyThinkingAndOmittedInputCapture(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [abc], models: ['*']}]")

	// Stream: content_block_start omits "thinking" and "input" (signature-only Gemini thought + zero-arg tool).
	r1 := pluginapi.RequestInterceptRequest{
		RequestID: "sigonly-s", CallerScope: "u", Model: "m",
		SourceFormat: "claude", ToFormat: "claude", Stream: true,
		Metadata: map[string]any{"selected_auth_index": "abc"},
		Body:     []byte(`{"messages":[{"role":"user","content":"go"}]}`),
	}
	after(r1)
	for _, ev := range []string{
		`data: {"type":"message_start"}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-only-stream"}}`,
		`data: {"type":"content_block_stop","index":0}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_zero","name":"ping"}}`,
		`data: {"type":"content_block_stop","index":1}`,
		`data: {"type":"message_stop"}`,
	} {
		chunk("sigonly-s", []byte(ev+"\n\n"))
	}
	r2 := r1
	r2.RequestID = "sigonly-s-next"
	r2.Body = []byte(`{"messages":[{"role":"user","content":"go"},{"role":"assistant","content":[{"type":"tool_use","id":"call_zero","name":"ping","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_zero","content":"pong"}]}]}`)
	got := after(r2)
	if !bytes.Contains(got, []byte(`"signature":"sig-only-stream"`)) || !bytes.Contains(got, []byte(`"thinking":""`)) {
		t.Fatalf("expected signature-only thinking stream captured & restored with thinking:\"\", got %s", got)
	}

	// Non-stream: thinking block omits "thinking" field.
	r3 := r1
	r3.RequestID = "sigonly-ns"
	r3.Stream = false
	r3.Body = []byte(`{"messages":[{"role":"user","content":"go2"}]}`)
	after(r3)
	capture("sigonly-ns", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","signature":"sig-only-ns"},{"type":"tool_use","id":"call_ns","name":"ping","input":{}}]}`), false)
	r4 := r3
	r4.RequestID = "sigonly-ns-next"
	r4.Body = []byte(`{"messages":[{"role":"user","content":"go2"},{"role":"assistant","content":[{"type":"tool_use","id":"call_ns","name":"ping","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_ns","content":"pong"}]}]}`)
	gotNS := after(r4)
	if !bytes.Contains(gotNS, []byte(`"signature":"sig-only-ns"`)) || !bytes.Contains(gotNS, []byte(`"thinking":""`)) {
		t.Fatalf("expected signature-only non-stream thinking captured & restored, got %s", gotNS)
	}
}

func TestRecentEventsCoalescedPerRequestWhileCountersExact(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [abc], models: ['*']}]")
	_ = callManagement(t, "POST", "/v0/management/plugins/relay-signature-compat/diagnostics/reset")

	var msgs []string
	msgs = append(msgs, `{"role":"user","content":"go"}`)
	for i := 1; i <= 25; i++ {
		reqID := fmt.Sprintf("turn-%d", i)
		r := pluginapi.RequestInterceptRequest{
			RequestID: reqID, CallerScope: "u-coalesce", Model: "m",
			SourceFormat: "claude", ToFormat: "claude",
			Metadata: map[string]any{"selected_auth_index": "abc"},
			Body:     []byte(`{"messages":[` + strings.Join(msgs, ",") + `]}`),
		}
		after(r)
		resp := fmt.Sprintf(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"sig-%d"},{"type":"tool_use","id":"call_%d","name":"f","input":{"n":%d}}]}`, i, i, i)
		capture(reqID, []byte(resp), false)
		msgs = append(msgs,
			fmt.Sprintf(`{"role":"assistant","content":[{"type":"tool_use","id":"call_%d","name":"f","input":{"n":%d}}]}`, i, i),
			fmt.Sprintf(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_%d","content":"ok"}]}`, i),
		)
	}

	_ = callManagement(t, "POST", "/v0/management/plugins/relay-signature-compat/diagnostics/reset")
	finalReq := pluginapi.RequestInterceptRequest{
		RequestID: "turn-final", CallerScope: "u-coalesce", Model: "m",
		SourceFormat: "claude", ToFormat: "claude",
		Metadata: map[string]any{"selected_auth_index": "abc"},
		Body:     []byte(`{"messages":[` + strings.Join(msgs, ",") + `]}`),
	}
	got := after(finalReq)
	if !bytes.Contains(got, []byte(`"signature":"sig-1"`)) || !bytes.Contains(got, []byte(`"signature":"sig-25"`)) {
		t.Fatalf("expected all 25 turns restored, got %s", got)
	}

	mu.Lock()
	hitCount := eventCounts["cache_hit"]
	events := snapshotRecentEventsLocked()
	mu.Unlock()
	if hitCount != 25 {
		t.Fatalf("eventCounts[cache_hit]=%d want 25", hitCount)
	}
	hitRows := 0
	for _, ev := range events {
		if ev.Event == "cache_hit" {
			hitRows++
		}
	}
	if hitRows != 1 {
		t.Fatalf("expected 1 coalesced cache_hit event row per request, got %d (events=%+v)", hitRows, events)
	}
}

func TestPlainTextAndAlreadySignedAssistantTurnsDoNotEmitFalseCacheMiss(t *testing.T) {
	var out bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(prev)

	configureTest(t, "diagnostics: true\nrules: [{auth-indexes: [abc], models: ['*']}]")
	baseReq := pluginapi.RequestInterceptRequest{
		CallerScope:  "u-plain-miss",
		Model:        "gemini-4-neon-cc-any",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Metadata:     map[string]any{"selected_auth_index": "abc"},
	}

	// Turn 1: capture a signed tool call.
	r1 := baseReq
	r1.RequestID = "pm-1"
	r1.Body = []byte(`{"messages":[{"role":"user","content":"start"}]}`)
	after(r1)
	capture("pm-1", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"th1","signature":"sig-1"},{"type":"tool_use","id":"call_1","name":"lookup","input":{"k":1}}]}`), false)

	// Turn 2: history contains Turn 1 (unsigned tool_use -> hit), followed by a plain-text
	// assistant reply (string and text-block array) and an already-signed tool turn.
	// None of the non-target assistant turns may emit cache_miss or cache_miss_empty.
	_ = callManagement(t, "POST", "/v0/management/plugins/relay-signature-compat/diagnostics/reset")
	out.Reset()
	r2 := baseReq
	r2.RequestID = "pm-2"
	r2.Body = []byte(`{"messages":[` +
		`{"role":"user","content":"start"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"lookup","input":{"k":1}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok"}]},` +
		`{"role":"assistant","content":[{"type":"text","text":"Here is the answer."}]},` +
		`{"role":"user","content":"follow-up 1"},` +
		`{"role":"assistant","content":"Plain string reply."},` +
		`{"role":"user","content":"follow-up 2"},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"kept","signature":"sig-kept"},{"type":"tool_use","id":"call_kept","name":"lookup","input":{"k":2}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_kept","content":"ok2"}]}` +
		`]}`)
	got := after(r2)
	if !bytes.Contains(got, []byte(`"signature":"sig-1"`)) {
		t.Fatalf("expected sig-1 restored, got %s", got)
	}
	if bytes.Contains(out.Bytes(), []byte("cache_miss")) {
		t.Fatalf("plain-text / already-signed assistant turns emitted false cache_miss: %s", out.String())
	}
	mu.Lock()
	missCount := eventCounts["cache_miss"] + eventCounts["cache_miss_empty"]
	mu.Unlock()
	if missCount != 0 {
		t.Fatalf("expected 0 cache_miss counts, got %d", missCount)
	}

	// Genuine uncached unsigned tool_use turn MUST still emit cache_miss.
	out.Reset()
	r3 := baseReq
	r3.RequestID = "pm-3"
	r3.Body = []byte(`{"messages":[` +
		`{"role":"user","content":"start"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"call_unknown","name":"lookup","input":{"k":9}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_unknown","content":"ok"}]}` +
		`]}`)
	after(r3)
	if !bytes.Contains(out.Bytes(), []byte("event=cache_miss\n")) {
		t.Fatalf("expected real cache_miss for uncached tool_use turn, got %s", out.String())
	}
}
