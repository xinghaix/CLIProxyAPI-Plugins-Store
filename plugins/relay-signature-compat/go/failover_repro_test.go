package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TestFailoverFromGeminiToClaudeGeminiRelayInjectsBypassSentinel reproduces the production
// deadlock when a conversation mixes a Gemini-protocol channel ("gemini-relay") and an
// Anthropic-protocol Gemini relay ("claude-relay", e.g. gemini-4-neon-cc-format aliased
// as gemini-4-neon):
//  1. Turn 1 executes on claude-relay (ToFormat="claude") -> captures native Claude thinking+sig.
//  2. Turn 2 executes on gemini-relay (ToFormat="gemini") -> captures native Gemini sig for
//     mcp__edge_hunt__switch_vision_analyze.
//  3. Turn 3 tries gemini-relay first (same RequestID), which times out with HTTP 524, and
//     CPA fails over the SAME RequestID to claude-relay (ToFormat="claude").
//     Turn 1 must restore its native Claude signature, AND Turn 2 (which missed claude-relay's
//     cache because it ran on gemini-relay) MUST receive a leading bypass thinking block
//     ("skip_thought_signature_validator") instead of being sent upstream unsigned.
//  4. Turn 4 continues on claude-relay and MUST hit exact-prefix cache for Turn 3's response!
func TestFailoverFromGeminiToClaudeGeminiRelayInjectsBypassSentinel(t *testing.T) {
	configureTest(t, `cross-protocol-fallback: auto
rules:
 - auth-indexes: [claude-relay, gemini-relay]
   models: ['gemini-4-*']`)

	extractBridgedToolDesc := func(t *testing.T, tagged []byte) string {
		t.Helper()
		var parsed struct {
			Tools []struct {
				Function struct {
					Description string `json:"description"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(tagged, &parsed); err != nil || len(parsed.Tools) == 0 {
			t.Fatalf("failed to parse bridged openai request: %v (%s)", err, tagged)
		}
		raw, _ := json.Marshal(parsed.Tools[0].Function.Description)
		return string(raw)
	}

	// --- Turn 1: OpenAI client -> claude-relay (aliased gemini-4-neon -> gemini-4-neon-cc-format) ---
	req1 := pluginapi.RequestInterceptRequest{
		RequestID:      "prod-t1-claude",
		CallerScope:    "sk-BdP-uAB1",
		Model:          "gemini-4-neon-cc-format",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "openai",
		ToFormat:       "claude",
		Stream:         true,
		Metadata:       map[string]any{"selected_auth_index": "claude-relay"},
		Body: []byte(`{
			"tools":[{"type":"function","function":{"name":"mcp__edge_hunt__switch_vision_analyze","description":"vision tool","parameters":{"type":"object"}}}],
			"messages":[{"role":"user","content":"inspect page"}]
		}`),
	}
	tagged1 := after(req1)
	desc1 := extractBridgedToolDesc(t, tagged1)
	_ = normalize(pluginapi.RequestTransformRequest{
		FromFormat: "openai",
		ToFormat:   "claude",
		Model:      "gemini-4-neon-cc-format",
		Body: []byte(`{
			"tools":[{"name":"mcp__edge_hunt__switch_vision_analyze","description":` + desc1 + `,"input_schema":{"type":"object"}}],
			"messages":[{"role":"user","content":[{"type":"text","text":"inspect page"}]}]
		}`),
	})
	for _, ev := range []string{
		`{"type":"message_start"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"step 1 thought"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"claude-relay-native-sig-t1"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_t1","name":"mcp__edge_hunt__switch_vision_analyze","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"step\":1}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_stop"}`,
	} {
		raw, _ := json.Marshal(pluginapi.ResponseTransformRequest{
			FromFormat:      "claude",
			ToFormat:        "openai",
			Model:           "gemini-4-neon-cc-format",
			Stream:          true,
			OriginalRequest: tagged1,
			Body:            []byte("data: " + ev),
		})
		if err := observeRaw(raw); err != nil {
			t.Fatalf("observe turn 1 failed: %v", err)
		}
	}
	completeRequest("prod-t1-claude")

	// --- Turn 2 (15:02:36 b9249b54a291): OpenAI client -> gemini-relay (ToFormat="gemini") ---
	gemSigT2 := fakeGeminiSig("vision-pos-116")
	req2 := pluginapi.RequestInterceptRequest{
		RequestID:      "prod-t2-gemini",
		CallerScope:    "sk-BdP-uAB1",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "openai",
		ToFormat:       "gemini",
		Stream:         true,
		Metadata:       map[string]any{"selected_auth_index": "gemini-relay"},
		Body: []byte(`{
			"tools":[{"type":"function","function":{"name":"mcp__edge_hunt__switch_vision_analyze","description":"vision tool","parameters":{"type":"object"}}}],
			"messages":[
				{"role":"user","content":"inspect page"},
				{"role":"assistant","tool_calls":[{"id":"call_t1","type":"function","function":{"name":"mcp__edge_hunt__switch_vision_analyze","arguments":"{\"step\":1}"}}]},
				{"role":"tool","tool_call_id":"call_t1","content":"step1 ok"},
				{"role":"user","content":"now analyze switch"}
			]
		}`),
	}
	tagged2 := after(req2)
	desc2 := extractBridgedToolDesc(t, tagged2)
	norm2Gem := normalize(pluginapi.RequestTransformRequest{
		FromFormat: "openai",
		ToFormat:   "gemini",
		Model:      "gemini-4-neon",
		Body: []byte(`{
			"tools":[{"functionDeclarations":[{"name":"mcp__edge_hunt__switch_vision_analyze","description":` + desc2 + `,"parametersJsonSchema":{"type":"object"}}]}],
			"contents":[
				{"role":"user","parts":[{"text":"inspect page"}]},
				{"role":"model","parts":[{"thoughtSignature":"skip_thought_signature_validator","functionCall":{"id":"call_t1","name":"mcp__edge_hunt__switch_vision_analyze","args":{"step":1}}}]},
				{"role":"user","parts":[{"functionResponse":{"id":"call_t1","name":"mcp__edge_hunt__switch_vision_analyze","response":{"result":"step1 ok"}}}]},
				{"role":"user","parts":[{"text":"now analyze switch"}]}
			]
		}`),
	})
	// Switching CLAUDE -> GEMINI must migrate Turn 1's thinking text ("step 1 thought") WITHOUT leaking claude-relay-native-sig-t1!
	if !bytes.Contains(norm2Gem, []byte(`"step 1 thought"`)) || bytes.Contains(norm2Gem, []byte("claude-relay-native-sig-t1")) {
		t.Fatalf("expected CLAUDE -> GEMINI switch to preserve Turn 1 thinking text without foreign signature, got: %s", norm2Gem)
	}
	for _, frame := range [][]byte{
		[]byte(`{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"analyzing vision"},{"functionCall":{"name":"mcp__edge_hunt__switch_vision_analyze","args":{"step":2}},"thoughtSignature":"` + gemSigT2 + `"}]},"finishReason":"STOP"}]}`),
		[]byte(`[DONE]`),
	} {
		raw, _ := json.Marshal(pluginapi.ResponseTransformRequest{
			FromFormat:      "gemini",
			ToFormat:        "openai",
			Model:           "gemini-4-neon",
			Stream:          true,
			OriginalRequest: tagged2,
			Body:            frame,
		})
		if err := observeRaw(raw); err != nil {
			t.Fatalf("observe turn 2 failed: %v", err)
		}
	}
	completeRequest("prod-t2-gemini")

	// --- Turn 3a (15:02:55 8eb13a5e45a7): First attempt hits gemini-relay, which hangs and 524s ---
	oaiTurn3Body := []byte(`{
		"tools":[{"type":"function","function":{"name":"mcp__edge_hunt__switch_vision_analyze","description":"vision tool","parameters":{"type":"object"}}}],
		"messages":[
			{"role":"user","content":"inspect page"},
			{"role":"assistant","tool_calls":[{"id":"call_t1","type":"function","function":{"name":"mcp__edge_hunt__switch_vision_analyze","arguments":"{\"step\":1}"}}]},
			{"role":"tool","tool_call_id":"call_t1","content":"step1 ok"},
			{"role":"user","content":"now analyze switch"},
			{"role":"assistant","tool_calls":[{"id":"call_116","type":"function","function":{"name":"mcp__edge_hunt__switch_vision_analyze","arguments":"{\"step\":2}"}}]},
			{"role":"tool","tool_call_id":"call_116","content":"vision analysis result"}
		]
	}`)
	req3Gem := pluginapi.RequestInterceptRequest{
		RequestID:      "prod-t3-failover",
		CallerScope:    "sk-BdP-uAB1",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "openai",
		ToFormat:       "gemini",
		Stream:         true,
		Metadata:       map[string]any{"selected_auth_index": "gemini-relay"},
		Body:           oaiTurn3Body,
	}
	tagged3Gem := after(req3Gem)
	desc3Gem := extractBridgedToolDesc(t, tagged3Gem)
	norm3Gem := normalize(pluginapi.RequestTransformRequest{
		FromFormat: "openai",
		ToFormat:   "gemini",
		Model:      "gemini-4-neon",
		Body: []byte(`{
			"tools":[{"functionDeclarations":[{"name":"mcp__edge_hunt__switch_vision_analyze","description":` + desc3Gem + `,"parametersJsonSchema":{"type":"object"}}]}],
			"contents":[
				{"role":"user","parts":[{"text":"inspect page"}]},
				{"role":"model","parts":[{"thoughtSignature":"skip_thought_signature_validator","functionCall":{"id":"call_t1","name":"mcp__edge_hunt__switch_vision_analyze","args":{"step":1}}}]},
				{"role":"user","parts":[{"functionResponse":{"id":"call_t1","name":"mcp__edge_hunt__switch_vision_analyze","response":{"result":"step1 ok"}}}]},
				{"role":"user","parts":[{"text":"now analyze switch"}]},
				{"role":"model","parts":[{"thoughtSignature":"skip_thought_signature_validator","functionCall":{"id":"call_116","name":"mcp__edge_hunt__switch_vision_analyze","args":{"step":2}}}]},
				{"role":"user","parts":[{"functionResponse":{"id":"call_116","name":"mcp__edge_hunt__switch_vision_analyze","response":{"result":"vision analysis result"}}}]}
			]
		}`),
	})
	if !bytes.Contains(norm3Gem, []byte(gemSigT2)) {
		t.Fatalf("expected gemini-relay attempt to restore gemSigT2, got: %s", norm3Gem)
	}

	// --- Turn 3b (15:07:57 8eb13a5e45a7): gemini-relay failed with HTTP 524; CPA fails over SAME RequestID to claude-relay! ---
	req3Claude := pluginapi.RequestInterceptRequest{
		RequestID:      "prod-t3-failover",
		CallerScope:    "sk-BdP-uAB1",
		Model:          "gemini-4-neon-cc-format",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "openai",
		ToFormat:       "claude",
		Stream:         true,
		Metadata:       map[string]any{"selected_auth_index": "claude-relay"},
		Body:           oaiTurn3Body,
	}
	tagged3Claude := after(req3Claude)
	desc3Claude := extractBridgedToolDesc(t, tagged3Claude)
	norm3Claude := normalize(pluginapi.RequestTransformRequest{
		FromFormat: "openai",
		ToFormat:   "claude",
		Model:      "gemini-4-neon-cc-format",
		Body: []byte(`{
			"tools":[{"name":"mcp__edge_hunt__switch_vision_analyze","description":` + desc3Claude + `,"input_schema":{"type":"object"}}],
			"messages":[
				{"role":"user","content":[{"type":"text","text":"inspect page"}]},
				{"role":"assistant","content":[{"type":"tool_use","id":"call_t1","name":"mcp__edge_hunt__switch_vision_analyze","input":{"step":1}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_t1","content":"step1 ok"}]},
				{"role":"user","content":[{"type":"text","text":"now analyze switch"}]},
				{"role":"assistant","content":[{"type":"tool_use","id":"call_116","name":"mcp__edge_hunt__switch_vision_analyze","input":{"step":2}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_116","content":"vision analysis result"}]}
			]
		}`),
	})

	var claudeOut struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []obj  `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(norm3Claude, &claudeOut); err != nil {
		t.Fatalf("decode normalized claude failover request: %v", err)
	}
	if len(claudeOut.Messages[1].Content) < 2 || claudeOut.Messages[1].Content[0]["signature"] != "claude-relay-native-sig-t1" {
		t.Fatalf("expected messages[1] to restore claude-relay-native-sig-t1, got: %#v", claudeOut.Messages[1].Content)
	}
	if len(claudeOut.Messages[4].Content) < 2 ||
		claudeOut.Messages[4].Content[0]["type"] != "thinking" ||
		claudeOut.Messages[4].Content[0]["signature"] != geminiBypassSentinel ||
		claudeOut.Messages[4].Content[0]["thinking"] != "analyzing vision" {
		t.Fatalf("expected missed Gemini-backed Claude tool_use turn (position 116) to preserve thinking %q with %q sentinel, got: %#v",
			"analyzing vision", geminiBypassSentinel, claudeOut.Messages[4].Content)
	}
	if bytes.Contains(norm3Claude, []byte(gemSigT2)) {
		t.Fatalf("foreign Gemini cryptographic signature must never leak onto Claude relay: %s", norm3Claude)
	}

	// --- Turn 3b succeeds on claude-relay and captures a new native Claude signature for Turn 3! ---
	for _, ev := range []string{
		`{"type":"message_start"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"turn 3 recovered"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"claude-relay-native-sig-t3"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_118","name":"mcp__edge_hunt__switch_vision_analyze","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"step\":3}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_stop"}`,
	} {
		raw, _ := json.Marshal(pluginapi.ResponseTransformRequest{
			FromFormat:      "claude",
			ToFormat:        "openai",
			Model:           "gemini-4-neon-cc-format",
			Stream:          true,
			OriginalRequest: tagged3Claude,
			Body:            []byte("data: " + ev),
		})
		if err := observeRaw(raw); err != nil {
			t.Fatalf("observe turn 3 failed: %v", err)
		}
	}
	completeRequest("prod-t3-failover")

	// --- Turn 4: Continue on claude-relay; Turn 1 & Turn 3 must BOTH hit exact-prefix cache, and Turn 2 keeps sentinel! ---
	req4 := req3Claude
	req4.RequestID = "prod-t4-claude"
	tagged4 := after(req4)
	desc4 := extractBridgedToolDesc(t, tagged4)
	norm4 := normalize(pluginapi.RequestTransformRequest{
		FromFormat: "openai",
		ToFormat:   "claude",
		Model:      "gemini-4-neon-cc-format",
		Body: []byte(`{
			"tools":[{"name":"mcp__edge_hunt__switch_vision_analyze","description":` + desc4 + `,"input_schema":{"type":"object"}}],
			"messages":[
				{"role":"user","content":[{"type":"text","text":"inspect page"}]},
				{"role":"assistant","content":[{"type":"tool_use","id":"call_t1","name":"mcp__edge_hunt__switch_vision_analyze","input":{"step":1}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_t1","content":"step1 ok"}]},
				{"role":"user","content":[{"type":"text","text":"now analyze switch"}]},
				{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"skip_thought_signature_validator"},{"type":"tool_use","id":"call_116","name":"mcp__edge_hunt__switch_vision_analyze","input":{"step":2}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_116","content":"vision analysis result"}]},
				{"role":"assistant","content":[{"type":"thinking","thinking":"echoed compat reasoning","signature":""},{"type":"tool_use","id":"call_118","name":"mcp__edge_hunt__switch_vision_analyze","input":{"step":3}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_118","content":"step3 ok"}]}
			]
		}`),
	})
	if !bytes.Contains(norm4, []byte(`"signature":"claude-relay-native-sig-t1"`)) ||
		!bytes.Contains(norm4, []byte(`"signature":"claude-relay-native-sig-t3"`)) {
		t.Fatalf("expected Turn 1 and Turn 3 native Claude signatures to hit exact-prefix cache even with sentinel & compat empty-sig blocks, got: %s", norm4)
	}
	if bytes.Contains(norm4, []byte(`"signature":""`)) {
		t.Fatalf("expected unsigned compat placeholder thinking block to be replaced cleanly by cached signed block: %s", norm4)
	}
}

func TestClaudeGeminiRelayForeignScrubAndRevocationSelfHealInjectsBypassSentinel(t *testing.T) {
	configureTest(t, `cross-protocol-fallback: auto
rules:
 - auth-indexes: [claude-gem-relay, anthropic-native]
   models: ['gemini-4-*', 'claude-*', 'opaque-relay-alias']`)

	// 1. Capture a native signature on claude-gem-relay.
	req1 := pluginapi.RequestInterceptRequest{
		RequestID:      "cgr-t1",
		CallerScope:    "caller-1",
		Model:          "gemini-4-neon-cc",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "claude-gem-relay"},
		Body:           []byte(`{"messages":[{"role":"user","content":"run"}]}`),
	}
	_ = after(req1)
	resp1, _ := json.Marshal(pluginapi.ResponseInterceptRequest{
		RequestID:  "cgr-t1",
		Kind:       "execution",
		StatusCode: 200,
		Body:       []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"plan","signature":"cgr-subchan-sig-1"},{"type":"tool_use","id":"t1","name":"lookup","input":{"a":1}}]}`),
	})
	if _, err := handleMethod(pluginabi.MethodResponseInterceptAfter, resp1); err != nil {
		t.Fatalf("capture failed: %v", err)
	}

	// 2. Next turn sends cgr-subchan-sig-1, and upstream subchannel rejects with 400 Invalid thought signature.
	turn2Body := []byte(`{"messages":[{"role":"user","content":"run"},{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"cgr-subchan-sig-1"},{"type":"tool_use","id":"t1","name":"lookup","input":{"a":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`)
	req2 := req1
	req2.RequestID = "cgr-t2-reject"
	req2.Body = turn2Body
	_ = after(req2)
	compRaw, _ := json.Marshal(pluginapi.RequestCompletion{
		RequestID:  "cgr-t2-reject",
		StatusCode: 502,
		Error:      `Upstream HTTP 400: {"error":{"message":"Invalid thought signature."}}`,
	})
	if _, err := handleMethod(pluginabi.MethodRequestComplete, compRaw); err != nil {
		t.Fatalf("complete failed: %v", err)
	}

	// 3. Retry on claude-gem-relay MUST scrub cgr-subchan-sig-1 AND inject skip_thought_signature_validator!
	req2Retry := req2
	req2Retry.RequestID = "cgr-t2-retry"
	healed := after(req2Retry)
	if bytes.Contains(healed, []byte("cgr-subchan-sig-1")) {
		t.Fatalf("revoked signature was not scrubbed: %s", healed)
	}
	if !bytes.Contains(healed, []byte(`"signature":"`+geminiBypassSentinel+`"`)) {
		t.Fatalf("expected Gemini-backed Claude relay to receive %q after scrubbing revoked sig, got: %s", geminiBypassSentinel, healed)
	}
	// Idempotency check: passing already-healed payload back into after() must return nil (no duplicate rewrite).
	req2Idemp := req2Retry
	req2Idemp.RequestID = "cgr-t2-idempotent"
	req2Idemp.Body = healed
	if dup := after(req2Idemp); len(dup) != 0 {
		t.Fatalf("expected already-sentinel-protected payload to be a no-op on repeat pass, got: %s", dup)
	}

	// 4. Opaque upstream relay model name with Gemini RequestedModel ("gemini-4-neon" -> "opaque-relay-alias")
	// ALSO gets bypass sentinel protection, whereas a real Claude upstream ("gemini-4-neon" -> "claude-sonnet-4-5") NEVER does!
	reqOpaqueAlias := pluginapi.RequestInterceptRequest{
		RequestID:      "opaque-alias-t2",
		CallerScope:    "caller-1",
		Model:          "opaque-relay-alias",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "claude-gem-relay"},
		Body:           []byte(`{"messages":[{"role":"user","content":"run"},{"role":"assistant","content":[{"type":"thinking","thinking":"compat reasoning","signature":""},{"type":"tool_use","id":"t1","name":"lookup","input":{"a":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`),
	}
	outOpaque := after(reqOpaqueAlias)
	if !bytes.Contains(outOpaque, []byte(`"signature":"`+geminiBypassSentinel+`"`)) || !bytes.Contains(outOpaque, []byte(`"thinking":"compat reasoning"`)) {
		t.Fatalf("expected opaque alias with Gemini RequestedModel to sign compat thinking block with sentinel, got: %s", outOpaque)
	}

	reqRealClaude := pluginapi.RequestInterceptRequest{
		RequestID:      "real-claude-t2",
		CallerScope:    "caller-1",
		Model:          "claude-sonnet-4-5",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "anthropic-native"},
		Body:           []byte(`{"messages":[{"role":"user","content":"run"},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"lookup","input":{"a":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`),
	}
	if outReal := after(reqRealClaude); bytes.Contains(outReal, []byte(geminiBypassSentinel)) {
		t.Fatalf("real Anthropic Claude model must never receive Gemini bypass sentinel even when mapped from gemini-* alias, got: %s", outReal)
	}
}

func TestStreamInBandErrorAndToollessRequestCompleteRevokesSignatures(t *testing.T) {
	configureTest(t, `cross-protocol-fallback: auto
rules:
 - auth-indexes: [claude-gem-relay, gemini-direct]
   models: ['gemini-4-*']`)

	// 1. Seed a local Claude signature in provenance.
	reqSeed := pluginapi.RequestInterceptRequest{
		RequestID:    "seed-1",
		CallerScope:  "caller-stream",
		Model:        "gemini-4-neon-cc",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Stream:       false,
		Metadata:     map[string]any{"selected_auth_index": "claude-gem-relay"},
		Body:         []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
	}
	_ = after(reqSeed)
	respSeed, _ := json.Marshal(pluginapi.ResponseInterceptRequest{
		RequestID:  "seed-1",
		Kind:       "execution",
		StatusCode: 200,
		Body:       []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"stream-bad-sig-1"},{"type":"tool_use","id":"c1","name":"fn","input":{}}]}`),
	})
	_, _ = handleMethod(pluginabi.MethodResponseInterceptAfter, respSeed)

	mu.Lock()
	revBase := eventCounts["signature_revoked"]
	upErrBase := eventCounts["upstream_error"]
	noSignedBase := eventCounts["no_signed_tool"]
	mu.Unlock()

	// Streaming request sends stream-bad-sig-1, then upstream sends an in-band SSE error frame
	// AND suppose HTTP headers were already 200 OK when MethodRequestComplete fires!
	reqStream := pluginapi.RequestInterceptRequest{
		RequestID:    "stream-err-1",
		CallerScope:  "caller-stream",
		Model:        "gemini-4-neon-cc",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Stream:       true,
		Metadata:     map[string]any{"selected_auth_index": "claude-gem-relay"},
		Body:         []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"stream-bad-sig-1"},{"type":"tool_use","id":"c1","name":"fn","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"ok"}]}]}`),
	}
	_ = after(reqStream)
	chunkRaw, _ := json.Marshal(map[string]any{
		"RequestID": "stream-err-1",
		"Body":      []byte(`data: {"type":"error","error":{"type":"api_error","message":"Upstream HTTP 400: Invalid thought signature."}}` + "\n\n"),
	})
	if _, err := handleMethod(pluginabi.MethodResponseInterceptStreamChunk, chunkRaw); err != nil {
		t.Fatalf("stream chunk failed: %v", err)
	}
	compRaw, _ := json.Marshal(pluginapi.RequestCompletion{
		RequestID:  "stream-err-1",
		StatusCode: 200,
		Error:      "",
	})
	if _, err := handleMethod(pluginabi.MethodRequestComplete, compRaw); err != nil {
		t.Fatalf("MethodRequestComplete failed: %v", err)
	}

	mu.Lock()
	revDelta := eventCounts["signature_revoked"] - revBase
	upErrDelta := eventCounts["upstream_error"] - upErrBase
	noSignedDelta := eventCounts["no_signed_tool"] - noSignedBase
	leakedPending := len(pendingSentSigs)
	mu.Unlock()
	if revDelta != 1 {
		t.Fatalf("expected signature_revoked delta=1 after in-band SSE error, got %d", revDelta)
	}
	if upErrDelta != 1 || noSignedDelta != 0 {
		t.Fatalf("expected upstream_error delta=1 and no_signed_tool delta=0 on SSE error frame, got upstream_error=%d no_signed_tool=%d", upErrDelta, noSignedDelta)
	}
	if leakedPending != 0 {
		t.Fatalf("expected pendingSentSigs to be cleaned up, got %d", leakedPending)
	}

	// 2. Tool-less cross-protocol request (activeTotal == 0, pendingSentTotal == 1) failing with 400 Invalid thought signature
	// MUST NOT be skipped by fastSkipMethod(MethodRequestComplete)!
	gemToollessSig := fakeGeminiSig("toolless-revoke-sig")
	now := time.Now()
	mu.Lock()
	recordSigOwnerLocked([]string{gemToollessSig}, "gemini-direct", targetFormatGemini, "gemini-4-neon", now.Add(time.Hour), now)
	mu.Unlock()

	oaiToolless := pluginapi.RequestInterceptRequest{
		RequestID:    "toolless-rev-1",
		CallerScope:  "caller-stream",
		Model:        "gemini-4-neon",
		SourceFormat: "openai",
		ToFormat:     "gemini",
		Stream:       false,
		Metadata:     map[string]any{"selected_auth_index": "gemini-direct"},
		Body:         []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"fn","arguments":"{}"},"extra_content":{"google":{"thought_signature":"` + gemToollessSig + `"}}}]},{"role":"tool","tool_call_id":"c1","content":"ok"}]}`),
	}
	_ = after(oaiToolless)
	if activeTotal.Load() != 0 || pendingSentTotal.Load() != 1 {
		t.Fatalf("expected activeTotal=0 and pendingSentTotal=1 for tool-less request, got active=%d pending=%d", activeTotal.Load(), pendingSentTotal.Load())
	}
	compToolless, _ := json.Marshal(pluginapi.RequestCompletion{
		RequestID:  "toolless-rev-1",
		StatusCode: 400,
		Error:      "HTTP 400: Invalid thought signature.",
	})
	if _, err := handleMethod(pluginabi.MethodRequestComplete, compToolless); err != nil {
		t.Fatalf("toolless MethodRequestComplete failed: %v", err)
	}
	mu.Lock()
	revDeltaAfter := eventCounts["signature_revoked"] - revBase
	leakedAfter := len(pendingSentSigs)
	mu.Unlock()
	if revDeltaAfter != 2 || leakedAfter != 0 || pendingSentTotal.Load() != 0 {
		t.Fatalf("expected tool-less 400 revocation via MethodRequestComplete, got revDelta=%d leaked=%d pendingTotal=%d",
			revDeltaAfter, leakedAfter, pendingSentTotal.Load())
	}

	// 3. Direct Gemini stream in-band JSON error frame (`{"error":{...}}`) ALSO revokes immediately and records upstream_error!
	gemStreamSig := fakeGeminiSig("gemini-stream-inband-sig")
	mu.Lock()
	recordSigOwnerLocked([]string{gemStreamSig}, "gemini-direct", targetFormatGemini, "gemini-4-neon", now.Add(time.Hour), now)
	mu.Unlock()
	reqGemStream := pluginapi.RequestInterceptRequest{
		RequestID:    "gem-stream-err-1",
		CallerScope:  "caller-stream",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Stream:       true,
		Metadata:     map[string]any{"selected_auth_index": "gemini-direct"},
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"functionCall":{"name":"fn","args":{}},"thoughtSignature":"` + gemStreamSig + `"}]},{"role":"user","parts":[{"functionResponse":{"name":"fn","response":{"ok":true}}}]}]}`),
	}
	_ = after(reqGemStream)
	gemChunkRaw, _ := json.Marshal(map[string]any{
		"RequestID": "gem-stream-err-1",
		"Body":      []byte(`data: {"error":{"code":400,"message":"Corrupted thought signature.","status":"INVALID_ARGUMENT"}}` + "\n\n"),
	})
	if _, err := handleMethod(pluginabi.MethodResponseInterceptStreamChunk, gemChunkRaw); err != nil {
		t.Fatalf("gemini stream chunk failed: %v", err)
	}
	mu.Lock()
	revDeltaFinal := eventCounts["signature_revoked"] - revBase
	upErrDeltaFinal := eventCounts["upstream_error"] - upErrBase
	mu.Unlock()
	if revDeltaFinal != 3 || upErrDeltaFinal != 2 {
		t.Fatalf("expected Gemini in-band SSE error to revoke signature and emit upstream_error, got revDelta=%d upErrDelta=%d", revDeltaFinal, upErrDeltaFinal)
	}
}

func TestCrossChannelThoughtPreservationIsolationAndAmbiguity(t *testing.T) {
	configureTest(t, `cross-protocol-fallback: auto
rules:
 - auth-indexes: [gem-a, gem-b, claude-gem]
   models: ['gemini-4-*']`)

	// 1. Capture two repeated zero-arg tool calls ("git_status") + one unique tool call ("read_unique") on gem-a.
	r1 := pluginapi.RequestInterceptRequest{
		RequestID:    "xc-1",
		CallerScope:  "caller-A",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Stream:       false,
		Metadata:     map[string]any{"selected_auth_index": "gem-a"},
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"start"}]}]}`),
	}
	_ = after(r1)
	capture("xc-1", []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"thought":true,"text":"thought-status-before"},{"functionCall":{"name":"git_status","args":{}},"thoughtSignature":"`+fakeGeminiSig("xc1")+`"}]},"finishReason":"STOP"}]}`), false)

	r2 := r1
	r2.RequestID = "xc-2"
	r2.Body = []byte(`{"contents":[
		{"role":"user","parts":[{"text":"start"}]},
		{"role":"model","parts":[{"functionCall":{"name":"git_status","args":{}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"git_status","response":{"clean":true}}}]}
	]}`)
	_ = after(r2)
	capture("xc-2", []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"thought":true,"text":"thought-read-unique"},{"functionCall":{"name":"read.unique","args":{"p":"a.go"}},"thoughtSignature":"`+fakeGeminiSig("xc2")+`"}]},"finishReason":"STOP"}]}`), false)

	r3 := r1
	r3.RequestID = "xc-3"
	r3.Body = []byte(`{"contents":[
		{"role":"user","parts":[{"text":"start"}]},
		{"role":"model","parts":[{"functionCall":{"name":"git_status","args":{}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"git_status","response":{"clean":true}}}]},
		{"role":"model","parts":[{"functionCall":{"name":"read.unique","args":{"p":"a.go"}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"read.unique","response":{"ok":1}}}]}
	]}`)
	_ = after(r3)
	capture("xc-3", []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"thought":true,"text":"thought-status-after"},{"functionCall":{"name":"git_status","args":{}},"thoughtSignature":"`+fakeGeminiSig("xc3")+`"}]},"finishReason":"STOP"}]}`), false)

	// 2. Switch to claude-gem (different protocol & credential, tool name sanitized "read.unique" -> "read_unique"):
	// byCrossSeq MUST accurately distinguish the two identical git_status({}) calls in order!
	rClaudeFull := pluginapi.RequestInterceptRequest{
		RequestID:      "xc-claude-full",
		CallerScope:    "caller-A",
		Model:          "gemini-4-neon-cc-format",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "claude-gem"},
		Body: []byte(`{"messages":[
			{"role":"user","content":"start"},
			{"role":"assistant","content":[{"type":"tool_use","id":"id1","name":"git_status","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"id1","content":"clean"}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"id2","name":"read_unique","input":{"p":"a.go"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"id2","content":"ok"}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"id3","name":"git_status","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"id3","content":"clean2"}]}
		]}`),
	}
	outFull := after(rClaudeFull)
	var parsedFull struct {
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(outFull, &parsedFull); err != nil {
		t.Fatalf("unmarshal full cross-channel claude: %v", err)
	}
	msgFirstThinking := func(idx int) string {
		arr, _ := parsedFull.Messages[idx].Content.([]any)
		if len(arr) == 0 {
			return ""
		}
		m, _ := arr[0].(obj)
		s, _ := m["thinking"].(string)
		return s
	}
	if msgFirstThinking(1) != "thought-status-before" ||
		msgFirstThinking(3) != "thought-read-unique" ||
		msgFirstThinking(5) != "thought-status-after" {
		t.Fatalf("byCrossSeq failed to disambiguate repeated zero-arg tool thoughts across channels: %s", outFull)
	}

	// 3. Different CallerScope ("caller-B") MUST NEVER see caller-A's cached thinking text!
	rCallerB := pluginapi.RequestInterceptRequest{
		RequestID:      "xc-caller-b",
		CallerScope:    "caller-B",
		Model:          "gemini-4-neon-cc-format",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "claude-gem"},
		Body: []byte(`{"messages":[
			{"role":"user","content":"start"},
			{"role":"assistant","content":[{"type":"tool_use","id":"id2","name":"read_unique","input":{"p":"a.go"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"id2","content":"ok"}]}
		]}`),
	}
	outCallerB := after(rCallerB)
	if bytes.Contains(outCallerB, []byte("thought-read-unique")) {
		t.Fatalf("cross-caller thinking text leak! caller-B saw caller-A thought: %s", outCallerB)
	}

	// 4. Context compaction (turn 1 pruned -> byCrossSeq misses, falls back to byCrossTurn):
	// - Unique turn ("read_unique") recovers "thought-read-unique" via byCrossTurn!
	// - Ambiguous turn ("git_status" with two different thoughts) fails closed to empty thinking "" + sentinel!
	rCompacted := pluginapi.RequestInterceptRequest{
		RequestID:      "xc-compacted",
		CallerScope:    "caller-A",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "gemini",
		ToFormat:       "gemini",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "gem-b"},
		Body: []byte(`{"contents":[
			{"role":"user","parts":[{"text":"summary after compaction"}]},
			{"role":"model","parts":[{"functionCall":{"name":"read.unique","args":{"p":"a.go"}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"read.unique","response":{"ok":1}}}]},
			{"role":"model","parts":[{"functionCall":{"name":"git_status","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"git_status","response":{"clean":true}}}]}
		]}`),
	}
	outCompacted := after(rCompacted)
	if !bytes.Contains(outCompacted, []byte("thought-read-unique")) {
		t.Fatalf("expected unique turn after compaction to recover thought via byCrossTurn on gem-b: %s", outCompacted)
	}
	if bytes.Contains(outCompacted, []byte("thought-status-before")) || bytes.Contains(outCompacted, []byte("thought-status-after")) {
		t.Fatalf("ambiguous zero-arg turn after compaction must fail closed and not guess thought: %s", outCompacted)
	}

	// 5. Uncached Gemini-backed Claude relay turns MUST NEVER emit empty `"thinking":""` alongside
	// skip_thought_signature_validator (otherwise upstream Claude->Gemini relays with `text,omitempty`
	// serialize bare `{"thought":true}`, which Vertex AI rejects with "Unsupported input part type: thought: true").
	if bytes.Contains(outCallerB, []byte(`"thinking":""`)) {
		t.Fatalf("uncached Gemini-backed Claude fallback must not emit empty thinking text: %s", outCallerB)
	}
	if !bytes.Contains(outCallerB, []byte(`"thinking":"`+claudeGeminiBypassThinkingText+`"`)) {
		t.Fatalf("expected non-empty fallback thinking placeholder %q, got: %s", claudeGeminiBypassThinkingText, outCallerB)
	}
	// Repeat pass on outCallerB must stay strictly idempotent (no duplicate rewrite).
	rCallerBRepeat := rCallerB
	rCallerBRepeat.RequestID = "xc-caller-b-repeat"
	rCallerBRepeat.Body = outCallerB
	if dup := after(rCallerBRepeat); len(dup) != 0 {
		t.Fatalf("expected non-empty sentinel thinking block to be idempotent on repeat pass, got: %s", dup)
	}
	// Incoming empty-text sentinel on Gemini-backed Claude relay must be upgraded to non-empty placeholder,
	// AND incoming bare unsigned {"thought":true,"text":""} on Gemini target must be stripped.
	rEmptySentinel := rCallerB
	rEmptySentinel.RequestID = "xc-empty-sentinel-upgrade"
	rEmptySentinel.Body = []byte(`{"messages":[
		{"role":"user","content":"start"},
		{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"skip_thought_signature_validator"},{"type":"tool_use","id":"id2","name":"read_unique","input":{"p":"a.go"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"id2","content":"ok"}]}
	]}`)
	upgraded := after(rEmptySentinel)
	if len(upgraded) == 0 || bytes.Contains(upgraded, []byte(`"thinking":""`)) || !bytes.Contains(upgraded, []byte(`"thinking":"`+claudeGeminiBypassThinkingText+`"`)) {
		t.Fatalf("expected incoming empty-text sentinel block to be upgraded to non-empty placeholder, got: %s", upgraded)
	}

	rGemBareThought := pluginapi.RequestInterceptRequest{
		RequestID:    "xc-gem-bare-thought",
		CallerScope:  "caller-B",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Stream:       false,
		Metadata:     map[string]any{"selected_auth_index": "gem-b"},
		Body: []byte(`{"contents":[
			{"role":"user","parts":[{"text":"hi"}]},
			{"role":"model","parts":[{"thought":true,"text":""},{"functionCall":{"name":"fn","args":{}},"thoughtSignature":"skip_thought_signature_validator"}]},
			{"role":"user","parts":[{"functionResponse":{"name":"fn","response":{"ok":true}}}]}
		]}`),
	}
	strippedGem := after(rGemBareThought)
	if len(strippedGem) == 0 || bytes.Contains(strippedGem, []byte(`"thought":true`)) {
		t.Fatalf("expected bare unsigned empty thought part to be stripped on Gemini target, got: %s", strippedGem)
	}
}

func TestMissingThoughtSignatureWithInvalidArgumentNeverRevokesAndRoundTripCanonicalization(t *testing.T) {
	// 1. Google's exact JSON error for missing thought_signature includes `"status":"INVALID_ARGUMENT"`.
	// isSignatureRejectionError MUST return false so valid local signatures are NEVER falsely revoked!
	missingErr := `{"type":"error","error":{"type":"api_error","message":"Upstream HTTP 400: {\"error\":{\"message\":\"Function call is missing a thought_signature in functionCall parts. This is required for tools to work correctly, and missing thought_signature may lead to degraded model performance. Additional data, function call ` + "`default_api:mcp__edge_hunt__hybrid_tool_call`" + ` , position 40. Please refer to https://aistudio.google.com/docs/thought-signatures for more details.\",\"type\":\"upstream_error\",\"param\":\"\",\"code\":400,\"status\":\"INVALID_ARGUMENT\"}}"}}`
	if isSignatureRejectionError(502, missingErr) || isSignatureRejectionError(400, missingErr) {
		t.Fatalf("missing thought_signature with status=INVALID_ARGUMENT must NEVER trigger signature revocation")
	}
	// Genuine invalid thought signature with INVALID_ARGUMENT MUST still revoke!
	invalidErr := `{"type":"error","error":{"type":"api_error","message":"Upstream HTTP 400: {\"error\":{\"message\":\"Invalid thought signature.\",\"status\":\"INVALID_ARGUMENT\",\"code\":400}}"}}`
	if !isSignatureRejectionError(502, invalidErr) || !isSignatureRejectionError(400, invalidErr) {
		t.Fatalf("genuine Invalid thought signature must still trigger signature revocation")
	}

	// 2. Same-channel Claude round-trip canonicalization:
	// Upstream emits:
	//   - tool_use BEFORE text, plus trailing newline in text, plus empty citations:[]
	//   - extra key on tool_use (e.g. caller/signature)
	//   - colon in tool_use.id ("call:hybrid:40") sanitized by CPA OpenAI->Claude to "call_hybrid_40"
	//   - float-formatted integer in input ({"limit": 10.0, "nested": [{"v": 1e2}]}) normalized by JS/Python to {"limit": 10, "nested": [{"v": 100}]}
	// Next turn via OpenAI->Claude round-trip MUST hit exact-prefix cache and restore the real signature!
	configureTest(t, `cross-protocol-fallback: auto
rules:
 - auth-indexes: [claude-relay]
   models: ['gemini-4-*']`)

	req1 := pluginapi.RequestInterceptRequest{
		RequestID:      "rt-canon-1",
		CallerScope:    "sk-canon",
		Model:          "gemini-4-neon-cc-format",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         true,
		Metadata:       map[string]any{"selected_auth_index": "claude-relay"},
		Body:           []byte(`{"messages":[{"role":"user","content":"run hybrid"}]}`),
	}
	_ = after(req1)
	for _, ev := range []string{
		`{"type":"message_start"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"deep reasoning"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"real-claude-sig-pos40"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call:hybrid:40","name":"mcp__edge_hunt__hybrid_tool_call","input":{},"caller":{"type":"custom"}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"limit\":10.0,\"nested\":[{\"v\":1e2}]}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":"","citations":[]}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"Running hybrid check.\n"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"message_stop"}`,
	} {
		chunk("rt-canon-1", []byte("data: "+ev+"\n\n"))
	}

	req2 := req1
	req2.RequestID = "rt-canon-2"
	req2.Body = []byte(`{"messages":[
		{"role":"user","content":"run hybrid"},
		{"role":"assistant","content":[
			{"type":"text","text":"Running hybrid check."},
			{"type":"tool_use","id":"call_hybrid_40","name":"mcp__edge_hunt__hybrid_tool_call","input":{"limit":10,"nested":[{"v":100}]}}
		]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_hybrid_40","content":"ok"}]}
	]}`)
	got2 := after(req2)
	if !bytes.Contains(got2, []byte(`"signature":"real-claude-sig-pos40"`)) {
		t.Fatalf("expected round-trip canonicalized tool turn to restore real-claude-sig-pos40, got: %s", got2)
	}
}

func TestSharedPoolBidirectionalRealSignatureSharing(t *testing.T) {
	// Real base64-shaped Gemini signatures (pass isAdmissibleGeminiReplaySig).
	gemSigReal := base64.StdEncoding.EncodeToString([]byte("real-gemini-pool-sig-turn-1-payload"))
	claudeSigReal := base64.StdEncoding.EncodeToString([]byte("real-claude-pool-sig-turn-2-payload"))
	gemSigBad := base64.StdEncoding.EncodeToString([]byte("revoked-gemini-pool-sig-payload-999"))
	opusSig := base64.StdEncoding.EncodeToString([]byte("isolated-claude-opus-sig-payload-01"))

	configureTest(t, `cross-protocol-fallback: auto
rules:
 - auth-indexes: [gem-neon, claude-neon]
   models: ['gemini-4-neon*']
   shared-pool: true
 - auth-indexes: [claude-neon, claude-other]
   models: ['claude-opus-*']`)

	sendDirectResp := func(reqID string, body []byte) {
		t.Helper()
		raw, _ := json.Marshal(pluginapi.ResponseInterceptRequest{
			RequestID:  reqID,
			Kind:       "execution",
			StatusCode: 200,
			Body:       body,
		})
		if _, err := handleMethod(pluginabi.MethodResponseInterceptAfter, raw); err != nil {
			t.Fatalf("MethodResponseInterceptAfter(%s) failed: %v", reqID, err)
		}
	}
	sendComplete := func(reqID string, status int, errMsg string) {
		t.Helper()
		raw, _ := json.Marshal(pluginapi.RequestCompletion{
			RequestID:  reqID,
			StatusCode: status,
			Error:      errMsg,
		})
		if _, err := handleMethod(pluginabi.MethodRequestComplete, raw); err != nil {
			t.Fatalf("MethodRequestComplete(%s) failed: %v", reqID, err)
		}
	}

	// Verify status API reflects shared-pool: true on rule 1 and false on rule 2.
	st := buildStatus(url.Values{})
	if len(st.Config.Rules) != 2 || !st.Config.Rules[0].SharedPool || st.Config.Rules[1].SharedPool {
		t.Fatalf("expected rule[0].SharedPool=true and rule[1].SharedPool=false, got: %+v", st.Config.Rules)
	}

	// 1. GEMINI -> CLAUDE (with alias model name on CLAUDE credential):
	// Turn 1 captured on gem-neon (gemini, gemini-4-neon).
	reqGem1 := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-gem-1",
		CallerScope:    "caller-A",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "gemini",
		ToFormat:       "gemini",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "gem-neon"},
		Body:           []byte(`{"contents":[{"role":"user","parts":[{"text":"run step 1"}]}]}`),
	}
	_ = after(reqGem1)
	sendDirectResp("sp-gem-1", []byte(`{"candidates":[{"content":{"role":"model","parts":[`+
		`{"thought":true,"text":"analyze neon pool"},`+
		`{"functionCall":{"name":"mcp__edge_hunt__hybrid_tool_call","args":{"limit":10}},"thoughtSignature":"`+gemSigReal+`"}`+
		`]}}]}`))

	// Turn 2 switches to claude-neon (upstream aliased model without "gemini" substring, RequestedModel="gemini-4-neon").
	reqCld2 := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-cld-2",
		CallerScope:    "caller-A",
		Model:          "upstream-aliased-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         true,
		Metadata:       map[string]any{"selected_auth_index": "claude-neon"},
		Body: []byte(`{"messages":[
			{"role":"user","content":"run step 1"},
			{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"mcp__edge_hunt__hybrid_tool_call","input":{"limit":10}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok-1"}]}
		]}`),
	}
	mu.Lock()
	poolHitsBefore1 := eventCounts["cache_hit_pool"]
	fbBefore1 := eventCounts["cross_protocol_fallback"]
	mu.Unlock()
	outCld2 := after(reqCld2)
	if !bytes.Contains(outCld2, []byte(`"signature":"`+gemSigReal+`"`)) {
		t.Fatalf("expected GEMINI->CLAUDE shared-pool to restore real signature %s, got: %s", gemSigReal, outCld2)
	}
	if !bytes.Contains(outCld2, []byte(`"thinking":"analyze neon pool"`)) {
		t.Fatalf("expected GEMINI->CLAUDE shared-pool to restore original thinking text, got: %s", outCld2)
	}
	if bytes.Contains(outCld2, []byte(geminiBypassSentinel)) {
		t.Fatalf("shared-pool hit must NOT emit bypass sentinel: %s", outCld2)
	}
	mu.Lock()
	poolDelta1 := eventCounts["cache_hit_pool"] - poolHitsBefore1
	fbDelta1 := eventCounts["cross_protocol_fallback"] - fbBefore1
	mu.Unlock()
	if poolDelta1 != 1 || fbDelta1 != 0 {
		t.Fatalf("expected cache_hit_pool delta=1 and cross_protocol_fallback delta=0, got pool=%d fb=%d", poolDelta1, fbDelta1)
	}

	// 2. CLAUDE -> GEMINI reverse direction (including stripping internal "gemini#" prefix):
	for _, ev := range []string{
		`{"type":"message_start"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"claude-side step 2"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"gemini#` + claudeSigReal + `"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_2","name":"search_code","input":{"q":"pool"}}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_stop"}`,
	} {
		chunk("sp-cld-2", []byte("data: "+ev+"\n\n"))
	}

	reqGem3 := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-gem-3",
		CallerScope:    "caller-A",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "gemini",
		ToFormat:       "gemini",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "gem-neon"},
		Body: []byte(`{"contents":[
			{"role":"user","parts":[{"text":"run step 1"}]},
			{"role":"model","parts":[{"functionCall":{"name":"mcp__edge_hunt__hybrid_tool_call","args":{"limit":10}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"mcp__edge_hunt__hybrid_tool_call","response":{"ok":1}}}]},
			{"role":"model","parts":[{"functionCall":{"name":"search_code","args":{"q":"pool"}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"search_code","response":{"ok":2}}}]}
		]}`),
	}
	outGem3 := after(reqGem3)
	if !bytes.Contains(outGem3, []byte(`"thoughtSignature":"`+claudeSigReal+`"`)) {
		t.Fatalf("expected CLAUDE->GEMINI shared-pool to restore bare real signature %s, got: %s", claudeSigReal, outGem3)
	}
	if bytes.Contains(outGem3, []byte(`gemini#`+claudeSigReal)) {
		t.Fatalf("CLAUDE->GEMINI shared-pool must strip provider prefix, got: %s", outGem3)
	}
	if !bytes.Contains(outGem3, []byte(`"text":"claude-side step 2"`)) {
		t.Fatalf("expected CLAUDE->GEMINI shared-pool to restore thinking text, got: %s", outGem3)
	}
	if bytes.Contains(outGem3, []byte(geminiBypassSentinel)) {
		t.Fatalf("CLAUDE->GEMINI shared-pool hit must NOT emit bypass sentinel: %s", outGem3)
	}

	// Verify status HitRate includes cache_hit_pool.
	stHits := buildStatus(url.Values{})
	if stHits.Counters["cache_hit_pool"] < 2 || stHits.Runtime.HitRate <= 0 {
		t.Fatalf("expected status HitRate > 0 and cache_hit_pool >= 2, got rate=%v counters=%v", stHits.Runtime.HitRate, stHits.Counters)
	}

	// 3. CallerScope isolation: caller-B MUST NEVER read caller-A's shared-pool real signature.
	reqCallerB := reqCld2
	reqCallerB.RequestID = "sp-caller-b"
	reqCallerB.CallerScope = "caller-B"
	outCallerB := after(reqCallerB)
	if bytes.Contains(outCallerB, []byte(gemSigReal)) || bytes.Contains(outCallerB, []byte("analyze neon pool")) {
		t.Fatalf("caller-B leaked caller-A shared-pool signature or thinking: %s", outCallerB)
	}

	// 4. Non-shared model on SAME credential (claude-opus-4-6) remains strictly isolated.
	reqOpus1 := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-opus-1",
		CallerScope:    "caller-A",
		Model:          "claude-opus-4-6",
		RequestedModel: "claude-opus-4-6",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         true,
		Metadata:       map[string]any{"selected_auth_index": "claude-neon"},
		Body:           []byte(`{"messages":[{"role":"user","content":"opus task"}]}`),
	}
	_ = after(reqOpus1)
	for _, ev := range []string{
		`{"type":"message_start"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"opus secret"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + opusSig + `"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"op_1","name":"read_file","input":{"p":"x"}}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_stop"}`,
	} {
		chunk("sp-opus-1", []byte("data: "+ev+"\n\n"))
	}
	reqOpusOther := reqOpus1
	reqOpusOther.RequestID = "sp-opus-other"
	reqOpusOther.Metadata = map[string]any{"selected_auth_index": "claude-other"}
	reqOpusOther.Body = []byte(`{"messages":[
		{"role":"user","content":"opus task"},
		{"role":"assistant","content":[{"type":"tool_use","id":"op_1","name":"read_file","input":{"p":"x"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"op_1","content":"done"}]}
	]}`)
	if outOpusOther := after(reqOpusOther); bytes.Contains(outOpusOther, []byte(opusSig)) {
		t.Fatalf("non-shared rule leaked signature across credentials: %s", outOpusOther)
	}

	// 5. Cold-restart CPA Gemini Responses carrier unwrapping:
	// Wipe RAM hot cache (saved / byCrossSeq / byCrossTurn), keeping only sigOwner provenance!
	mu.Lock()
	saved = map[digest]entry{}
	byTurn = map[digest]turnSlot{}
	byCrossSeq = map[digest]turnSlot{}
	byCrossTurn = map[digest]turnSlot{}
	savedBytes = 0
	mu.Unlock()

	carrier := cpaGeminiRespCarrierPfx + "a1:t:" + base64.StdEncoding.EncodeToString([]byte(gemSigReal))
	reqCarrierSamePool := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-carrier-unwrap",
		CallerScope:    "caller-A",
		Model:          "upstream-aliased-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "claude-neon"},
		Body: []byte(`{"messages":[
			{"role":"user","content":"cold restart"},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"","signature":"` + carrier + `"},
				{"type":"tool_use","id":"c_cold","name":"run_cmd","input":{"cmd":"ls"}}
			]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"c_cold","content":"ok"}]}
		]}`),
	}
	outUnwrap := after(reqCarrierSamePool)
	if !bytes.Contains(outUnwrap, []byte(`"signature":"`+gemSigReal+`"`)) || bytes.Contains(outUnwrap, []byte(cpaGeminiRespCarrierPfx)) {
		t.Fatalf("expected same-pool Responses carrier to unwrap to bare %s, got: %s", gemSigReal, outUnwrap)
	}
	if bytes.Contains(outUnwrap, []byte(`"thinking":""`)) {
		t.Fatalf("unwrapped carrier with empty thinking must fill non-empty placeholder, got: %s", outUnwrap)
	}
	// Non-pool credential MUST scrub the carrier (never leak carrier envelope or gemSigReal).
	reqCarrierOther := reqCarrierSamePool
	reqCarrierOther.RequestID = "sp-carrier-foreign"
	reqCarrierOther.Model = "claude-opus-4-6"
	reqCarrierOther.RequestedModel = "claude-opus-4-6"
	reqCarrierOther.Metadata = map[string]any{"selected_auth_index": "claude-other"}
	outCarrierOther := after(reqCarrierOther)
	if bytes.Contains(outCarrierOther, []byte(cpaGeminiRespCarrierPfx)) || bytes.Contains(outCarrierOther, []byte(gemSigReal)) {
		t.Fatalf("non-pool credential must scrub foreign Gemini Responses carrier, got: %s", outCarrierOther)
	}

	// 6. Pool-wide 400 Invalid thought signature revocation & hot-cache eviction:
	reqGemBad := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-bad-1",
		CallerScope:    "caller-A",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "gemini",
		ToFormat:       "gemini",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "gem-neon"},
		Body:           []byte(`{"contents":[{"role":"user","parts":[{"text":"bad sig test"}]}]}`),
	}
	_ = after(reqGemBad)
	sendDirectResp("sp-bad-1", []byte(`{"candidates":[{"content":{"role":"model","parts":[`+
		`{"thought":true,"text":"bad thought"},`+
		`{"functionCall":{"name":"bad_fn","args":{}},"thoughtSignature":"`+gemSigBad+`"}`+
		`]}}]}`))

	reqCldBad := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-bad-2",
		CallerScope:    "caller-A",
		Model:          "upstream-aliased-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "claude-neon"},
		Body: []byte(`{"messages":[
			{"role":"user","content":"bad sig test"},
			{"role":"assistant","content":[{"type":"tool_use","id":"bad_1","name":"bad_fn","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"bad_1","content":"ok"}]}
		]}`),
	}
	outCldBad := after(reqCldBad)
	if !bytes.Contains(outCldBad, []byte(gemSigBad)) {
		t.Fatalf("expected pool hit before revocation, got: %s", outCldBad)
	}
	// Upstream rejects gemSigBad on claude-neon with 400 Invalid thought signature.
	sendComplete("sp-bad-2", 502, `Upstream HTTP 400: {"error":{"message":"Invalid thought signature.","status":"INVALID_ARGUMENT","code":400}}`)
	// Retry on BOTH claude-neon and gem-neon must NOT replay revoked gemSigBad!
	reqCldRetry := reqCldBad
	reqCldRetry.RequestID = "sp-bad-retry-cld"
	outCldRetry := after(reqCldRetry)
	if bytes.Contains(outCldRetry, []byte(gemSigBad)) {
		t.Fatalf("revoked pool signature must not replay on claude-neon: %s", outCldRetry)
	}
	reqGemRetry := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-bad-retry-gem",
		CallerScope:    "caller-A",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "gemini",
		ToFormat:       "gemini",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "gem-neon"},
		Body: []byte(`{"contents":[
			{"role":"user","parts":[{"text":"bad sig test"}]},
			{"role":"model","parts":[{"functionCall":{"name":"bad_fn","args":{}},"thoughtSignature":"`+gemSigBad+`"}]},
			{"role":"user","parts":[{"functionResponse":{"name":"bad_fn","response":{"ok":true}}}]}
		]}`),
	}
	outGemRetry := after(reqGemRetry)
	if bytes.Contains(outGemRetry, []byte(gemSigBad)) || !bytes.Contains(outGemRetry, []byte(geminiBypassSentinel)) {
		t.Fatalf("pool-wide revocation must scrub revoked sig on gem-neon and inject sentinel, got: %s", outGemRetry)
	}

	// 7. Hot-reload toggling shared-pool: true -> false stops cross-credential sharing while keeping local cache intact.
	gemSigKeep := base64.StdEncoding.EncodeToString([]byte("hot-reload-local-keep-sig-payload-7"))
	reqKeep1 := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-keep-1",
		CallerScope:    "caller-A",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "gemini",
		ToFormat:       "gemini",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "gem-neon"},
		Body:           []byte(`{"contents":[{"role":"user","parts":[{"text":"hot reload keep"}]}]}`),
	}
	_ = after(reqKeep1)
	sendDirectResp("sp-keep-1", []byte(`{"candidates":[{"content":{"role":"model","parts":[`+
		`{"thought":true,"text":"keep local thought"},`+
		`{"functionCall":{"name":"keep_fn","args":{}},"thoughtSignature":"`+gemSigKeep+`"}`+
		`]}}]}`))

	var nextCfg config
	nextRules, err := nextCfg.parseRules([]byte(`cross-protocol-fallback: auto
rules:
 - auth-indexes: [gem-neon, claude-neon]
   models: ['gemini-4-neon*']
   shared-pool: false`))
	if err != nil {
		t.Fatalf("parseRules hot reload failed: %v", err)
	}
	reconfigure(nextRules, nextCfg)

	// claude-neon must NO LONGER get gemSigKeep after shared-pool turned off.
	reqCldAfterOff := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-keep-cld-off",
		CallerScope:    "caller-A",
		Model:          "upstream-aliased-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "claude-neon"},
		Body: []byte(`{"messages":[
			{"role":"user","content":"hot reload keep"},
			{"role":"assistant","content":[{"type":"tool_use","id":"k1","name":"keep_fn","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"k1","content":"ok"}]}
		]}`),
	}
	outCldOff := after(reqCldAfterOff)
	if bytes.Contains(outCldOff, []byte(gemSigKeep)) {
		t.Fatalf("after hot-reloading shared-pool=false, claude-neon must not receive gemSigKeep: %s", outCldOff)
	}
	// gem-neon itself MUST still hit its own preserved hot cache!
	reqGemAfterOff := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-keep-gem-still",
		CallerScope:    "caller-A",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "gemini",
		ToFormat:       "gemini",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "gem-neon"},
		Body: []byte(`{"contents":[
			{"role":"user","parts":[{"text":"hot reload keep"}]},
			{"role":"model","parts":[{"functionCall":{"name":"keep_fn","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"keep_fn","response":{"ok":true}}}]}
		]}`),
	}
	outGemStill := after(reqGemAfterOff)
	if !bytes.Contains(outGemStill, []byte(gemSigKeep)) {
		t.Fatalf("gem-neon own hot cache should survive toggling shared-pool=false, got: %s", outGemStill)
	}

	// 8. Cross-protocol translated path (openai -> gemini -> openai -> claude) & tool-less Responses carrier unwrap:
	configureTest(t, `cross-protocol-fallback: auto
rules:
 - auth-indexes: [gem-neon, claude-neon]
   models: ['gemini-4-neon*']
   shared-pool: true`)
	gemSigTrans := base64.StdEncoding.EncodeToString([]byte("translated-shared-pool-sig-payload-88"))
	rOpen1 := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-trans-1",
		CallerScope:    "caller-T",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "openai",
		ToFormat:       "gemini",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "gem-neon"},
		Body:           []byte(`{"tools":[{"type":"function","function":{"name":"hybrid_call","description":"run"}}],"messages":[{"role":"user","content":"go"}]}`),
	}
	taggedOpen1 := after(rOpen1)
	if len(taggedOpen1) == 0 {
		t.Fatalf("expected ticket injected on openai->gemini request")
	}
	var mOpen1 obj
	if !decode(taggedOpen1, &mOpen1) {
		t.Fatalf("decode taggedOpen1 failed")
	}
	toolDesc1 := mOpen1["tools"].([]any)[0].(obj)["function"].(obj)["description"].(string)
	_ = normalize(pluginapi.RequestTransformRequest{
		FromFormat: "openai",
		ToFormat:   "gemini",
		Body:       []byte(`{"tools":[{"functionDeclarations":[{"name":"hybrid_call","description":` + mustJSONString(t, toolDesc1) + `}]}],"contents":[{"role":"user","parts":[{"text":"go"}]}]}`),
	})
	rawObs1, _ := json.Marshal(pluginapi.ResponseTransformRequest{
		FromFormat:      "gemini",
		ToFormat:        "openai",
		Model:           "gemini-4-neon",
		Stream:          false,
		OriginalRequest: taggedOpen1,
		Body: []byte(`{"candidates":[{"content":{"role":"model","parts":[` +
			`{"thought":true,"text":"translated pool thought"},` +
			`{"functionCall":{"name":"hybrid_call","args":{"x":1}},"thoughtSignature":"` + gemSigTrans + `"}` +
			`]}}]}`),
	})
	if err := observeRaw(rawObs1); err != nil {
		t.Fatalf("observe translated turn 1 failed: %v", err)
	}

	// Turn 2: openai -> claude on claude-neon (aliased model).
	rOpen2 := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-trans-2",
		CallerScope:    "caller-T",
		Model:          "upstream-aliased-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "openai",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "claude-neon"},
		Body:           []byte(`{"tools":[{"type":"function","function":{"name":"hybrid_call","description":"run"}}],"messages":[{"role":"user","content":"go"}]}`),
	}
	taggedOpen2 := after(rOpen2)
	var mOpen2 obj
	if !decode(taggedOpen2, &mOpen2) {
		t.Fatalf("decode taggedOpen2 failed")
	}
	toolDesc2 := mOpen2["tools"].([]any)[0].(obj)["function"].(obj)["description"].(string)
	normOut2 := normalize(pluginapi.RequestTransformRequest{
		FromFormat: "openai",
		ToFormat:   "claude",
		Body: []byte(`{"tools":[{"name":"hybrid_call","description":` + mustJSONString(t, toolDesc2) + `,"input_schema":{"type":"object"}}],"messages":[` +
			`{"role":"user","content":"go"},` +
			`{"role":"assistant","content":[{"type":"tool_use","id":"call_t1","name":"hybrid_call","input":{"x":1}}]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_t1","content":"ok"}]}` +
			`]}`),
	})
	if !bytes.Contains(normOut2, []byte(`"signature":"`+gemSigTrans+`"`)) {
		t.Fatalf("expected translated openai->claude shared-pool hit to restore real sig %s, got: %s", gemSigTrans, normOut2)
	}
	if !bytes.Contains(normOut2, []byte(`"thinking":"translated pool thought"`)) || bytes.Contains(normOut2, []byte(geminiBypassSentinel)) {
		t.Fatalf("expected translated openai->claude shared-pool hit with thought and no sentinel, got: %s", normOut2)
	}

	// Tool-less openai-response -> claude with same-pool carrier unwraps to bare gemSigTrans.
	carrierTrans := cpaGeminiRespCarrierPfx + "a2:t:" + base64.StdEncoding.EncodeToString([]byte(gemSigTrans))
	rRespToolless := pluginapi.RequestInterceptRequest{
		RequestID:      "sp-resp-toolless",
		CallerScope:    "caller-T",
		Model:          "upstream-aliased-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "openai-response",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "claude-neon"},
		Body:           []byte(`{"input":[{"type":"reasoning","encrypted_content":"` + carrierTrans + `"},{"type":"message","role":"user","content":"hi"}]}`),
	}
	outRespToolless := after(rRespToolless)
	if !bytes.Contains(outRespToolless, []byte(`"encrypted_content":"`+gemSigTrans+`"`)) || bytes.Contains(outRespToolless, []byte(cpaGeminiRespCarrierPfx)) {
		t.Fatalf("expected tool-less openai-response->claude same-pool carrier to unwrap to bare %s, got: %s", gemSigTrans, outRespToolless)
	}
}

func mustJSONString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal string: %v", err)
	}
	return string(b)
}

func TestParallelToolReorderingDroppedCommentaryAndSSEStartInput(t *testing.T) {
	sigClaude4 := base64.StdEncoding.EncodeToString([]byte("real-claude-4-parallel-tools-sig-01"))
	sigGem4 := base64.StdEncoding.EncodeToString([]byte("real-gemini-4-parallel-tools-sig-02"))
	sigStartIn := base64.StdEncoding.EncodeToString([]byte("real-sse-start-input-sig-03"))

	configureTest(t, `cross-protocol-fallback: auto
rules:
 - auth-indexes: [claude-solo]
   models: ['gemini-4-*']
 - auth-indexes: [gem-pool, claude-pool]
   models: ['gemini-4-neon*']
   shared-pool: true`)

	// 1. Same-credential CLAUDE -> CLAUDE (shared-pool=false):
	// Capture [thinking, text("Reading 4 files."), 4 parallel mcp__edge_hunt__scene_read_file calls].
	reqC1 := pluginapi.RequestInterceptRequest{
		RequestID:      "par-c1",
		CallerScope:    "caller-P",
		Model:          "gemini-4-neon-cc-any",
		RequestedModel: "gemini-4-neon-cc-any",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         true,
		Metadata:       map[string]any{"selected_auth_index": "claude-solo"},
		Body:           []byte(`{"messages":[{"role":"user","content":"read 4 scene files"}]}`),
	}
	_ = after(reqC1)
	for _, ev := range []string{
		`{"type":"message_start"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"parallel read plan"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + sigClaude4 + `"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Reading 4 files."}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_1","name":"mcp__edge_hunt__scene_read_file","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"file\":\"a.json\"}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"call_2","name":"mcp__edge_hunt__scene_read_file","input":{}}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{\"file\":\"b.json\"}"}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"call_3","name":"mcp__edge_hunt__scene_read_file","input":{}}}`,
		`{"type":"content_block_delta","index":4,"delta":{"type":"input_json_delta","partial_json":"{\"file\":\"c.json\"}"}}`,
		`{"type":"content_block_stop","index":4}`,
		`{"type":"content_block_start","index":5,"content_block":{"type":"tool_use","id":"call_4","name":"mcp__edge_hunt__scene_read_file","input":{}}}`,
		`{"type":"content_block_delta","index":5,"delta":{"type":"input_json_delta","partial_json":"{\"file\":\"d.json\"}"}}`,
		`{"type":"content_block_stop","index":5}`,
		`{"type":"message_stop"}`,
	} {
		chunk("par-c1", []byte("data: "+ev+"\n\n"))
	}

	// 1a. Replay with shuffled order [3, 1, 4, 2] AND same text -> exact cache_hit!
	reqC2Shuffled := reqC1
	reqC2Shuffled.RequestID = "par-c2-shuffled"
	reqC2Shuffled.Body = []byte(`{"messages":[
		{"role":"user","content":"read 4 scene files"},
		{"role":"assistant","content":[
			{"type":"text","text":"Reading 4 files."},
			{"type":"tool_use","id":"call_3","name":"mcp__edge_hunt__scene_read_file","input":{"file":"c.json"}},
			{"type":"tool_use","id":"call_1","name":"mcp__edge_hunt__scene_read_file","input":{"file":"a.json"}},
			{"type":"tool_use","id":"call_4","name":"mcp__edge_hunt__scene_read_file","input":{"file":"d.json"}},
			{"type":"tool_use","id":"call_2","name":"mcp__edge_hunt__scene_read_file","input":{"file":"b.json"}}
		]},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"call_3","content":"c"},
			{"type":"tool_result","tool_use_id":"call_1","content":"a"},
			{"type":"tool_result","tool_use_id":"call_4","content":"d"},
			{"type":"tool_result","tool_use_id":"call_2","content":"b"}
		]}
	]}`)
	outC2Shuffled := after(reqC2Shuffled)
	if !bytes.Contains(outC2Shuffled, []byte(`"signature":"`+sigClaude4+`"`)) || bytes.Contains(outC2Shuffled, []byte(geminiBypassSentinel)) {
		t.Fatalf("expected shuffled 4-parallel-tool turn to restore real signature %s, got: %s", sigClaude4, outC2Shuffled)
	}

	// 1b. Replay with commentary text dropped by client + shuffled order + regenerated IDs -> still restores real sig!
	reqC2NoText := reqC1
	reqC2NoText.RequestID = "par-c2-notext"
	reqC2NoText.Body = []byte(`{"messages":[
		{"role":"user","content":"read 4 scene files"},
		{"role":"assistant","content":[
			{"type":"tool_use","id":"new_4","name":"mcp__edge_hunt__scene_read_file","input":{"file":"d.json"}},
			{"type":"tool_use","id":"new_2","name":"mcp__edge_hunt__scene_read_file","input":{"file":"b.json"}},
			{"type":"tool_use","id":"new_1","name":"mcp__edge_hunt__scene_read_file","input":{"file":"a.json"}},
			{"type":"tool_use","id":"new_3","name":"mcp__edge_hunt__scene_read_file","input":{"file":"c.json"}}
		]},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"new_4","content":"d"},
			{"type":"tool_result","tool_use_id":"new_2","content":"b"},
			{"type":"tool_result","tool_use_id":"new_1","content":"a"},
			{"type":"tool_result","tool_use_id":"new_3","content":"c"}
		]}
	]}`)
	outC2NoText := after(reqC2NoText)
	if !bytes.Contains(outC2NoText, []byte(`"signature":"`+sigClaude4+`"`)) || bytes.Contains(outC2NoText, []byte(geminiBypassSentinel)) {
		t.Fatalf("expected dropped-commentary shuffled 4-parallel-tool turn to restore real signature %s, got: %s", sigClaude4, outC2NoText)
	}

	// 1c. Security check: TAMPERED non-empty visible text MUST STILL fail closed!
	reqC2Tampered := reqC1
	reqC2Tampered.RequestID = "par-c2-tampered"
	reqC2Tampered.Body = []byte(`{"messages":[
		{"role":"user","content":"read 4 scene files"},
		{"role":"assistant","content":[
			{"type":"text","text":"TAMPERED TEXT!"},
			{"type":"tool_use","id":"call_1","name":"mcp__edge_hunt__scene_read_file","input":{"file":"a.json"}},
			{"type":"tool_use","id":"call_2","name":"mcp__edge_hunt__scene_read_file","input":{"file":"b.json"}},
			{"type":"tool_use","id":"call_3","name":"mcp__edge_hunt__scene_read_file","input":{"file":"c.json"}},
			{"type":"tool_use","id":"call_4","name":"mcp__edge_hunt__scene_read_file","input":{"file":"d.json"}}
		]},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"call_1","content":"a"},
			{"type":"tool_result","tool_use_id":"call_2","content":"b"},
			{"type":"tool_result","tool_use_id":"call_3","content":"c"},
			{"type":"tool_result","tool_use_id":"call_4","content":"d"}
		]}
	]}`)
	if outTampered := after(reqC2Tampered); bytes.Contains(outTampered, []byte(sigClaude4)) {
		t.Fatalf("tampered visible text must NOT restore cached signature: %s", outTampered)
	}

	// 2. GEMINI -> CLAUDE (shared-pool=true) with 4 parallel functionCalls where sibling parts
	// repeat identical FirstFuncSig, commentary text dropped, and parallel order shuffled!
	reqG1 := pluginapi.RequestInterceptRequest{
		RequestID:      "par-g1",
		CallerScope:    "caller-PG",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "gemini",
		ToFormat:       "gemini",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "gem-pool"},
		Body:           []byte(`{"contents":[{"role":"user","parts":[{"text":"read 4 files on gemini"}]}]}`),
	}
	_ = after(reqG1)
	rawG1Resp, _ := json.Marshal(pluginapi.ResponseInterceptRequest{
		RequestID:  "par-g1",
		Kind:       "execution",
		StatusCode: 200,
		Body: []byte(`{"candidates":[{"content":{"role":"model","parts":[` +
			`{"thought":true,"text":"gemini 4-tool thought"},` +
			`{"text":"Reading now."},` +
			`{"functionCall":{"name":"mcp__edge_hunt__scene_read_file","args":{"file":"1.json"}},"thoughtSignature":"` + sigGem4 + `"},` +
			`{"functionCall":{"name":"mcp__edge_hunt__scene_read_file","args":{"file":"2.json"}},"thoughtSignature":"` + sigGem4 + `"},` +
			`{"functionCall":{"name":"mcp__edge_hunt__scene_read_file","args":{"file":"3.json"}}},` +
			`{"functionCall":{"name":"mcp__edge_hunt__scene_read_file","args":{"file":"4.json"}}}` +
			`]}}]}`),
	})
	if _, err := handleMethod(pluginabi.MethodResponseInterceptAfter, rawG1Resp); err != nil {
		t.Fatalf("capture par-g1 failed: %v", err)
	}

	reqG2Claude := pluginapi.RequestInterceptRequest{
		RequestID:      "par-g2-claude",
		CallerScope:    "caller-PG",
		Model:          "gemini-4-neon-cc-format",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "claude-pool"},
		Body: []byte(`{"messages":[
			{"role":"user","content":"read 4 files on gemini"},
			{"role":"assistant","content":[
				{"type":"tool_use","id":"x4","name":"mcp__edge_hunt__scene_read_file","input":{"file":"4.json"}},
				{"type":"tool_use","id":"x2","name":"mcp__edge_hunt__scene_read_file","input":{"file":"2.json"}},
				{"type":"tool_use","id":"x1","name":"mcp__edge_hunt__scene_read_file","input":{"file":"1.json"}},
				{"type":"tool_use","id":"x3","name":"mcp__edge_hunt__scene_read_file","input":{"file":"3.json"}}
			]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"x4","content":"4"},
				{"type":"tool_result","tool_use_id":"x2","content":"2"},
				{"type":"tool_result","tool_use_id":"x1","content":"1"},
				{"type":"tool_result","tool_use_id":"x3","content":"3"}
			]}
		]}`),
	}
	outG2Claude := after(reqG2Claude)
	if !bytes.Contains(outG2Claude, []byte(`"signature":"`+sigGem4+`"`)) || !bytes.Contains(outG2Claude, []byte("gemini 4-tool thought")) || bytes.Contains(outG2Claude, []byte(geminiBypassSentinel)) {
		t.Fatalf("expected GEMINI->CLAUDE shared-pool 4-parallel-tool shuffled + commentary-dropped turn to restore real sig %s, got: %s", sigGem4, outG2Claude)
	}

	// 3. sseParser must not overwrite non-empty content_block_start.input with an empty "{}" input_json_delta.
	reqStartIn := reqC1
	reqStartIn.RequestID = "par-start-in-1"
	reqStartIn.Body = []byte(`{"messages":[{"role":"user","content":"start input test"}]}`)
	_ = after(reqStartIn)
	for _, ev := range []string{
		`{"type":"message_start"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"start input plan"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + sigStartIn + `"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_si_1","name":"mcp__edge_hunt__scene_read_file","input":{"file":"keep.json"}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_stop"}`,
	} {
		chunk("par-start-in-1", []byte("data: "+ev+"\n\n"))
	}
	reqStartIn2 := reqC1
	reqStartIn2.RequestID = "par-start-in-2"
	reqStartIn2.Body = []byte(`{"messages":[
		{"role":"user","content":"start input test"},
		{"role":"assistant","content":[{"type":"tool_use","id":"call_si_1","name":"mcp__edge_hunt__scene_read_file","input":{"file":"keep.json"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_si_1","content":"ok"}]}
	]}`)
	outStartIn2 := after(reqStartIn2)
	if !bytes.Contains(outStartIn2, []byte(`"signature":"`+sigStartIn+`"`)) {
		t.Fatalf("expected non-empty content_block_start.input to survive empty {} delta and restore %s, got: %s", sigStartIn, outStartIn2)
	}
}
