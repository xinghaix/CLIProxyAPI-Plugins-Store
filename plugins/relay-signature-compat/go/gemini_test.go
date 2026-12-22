package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func fakeGeminiSig(label string) string {
	// Valid base64 >= 12 chars with decoded payload >= 8 bytes (mimics Vertex/Gemini signature shape).
	raw := append([]byte{0x01, 0x8f, 0x3d, 0x6b, 0x5f}, []byte("sig-payload-"+label)...)
	return base64.StdEncoding.EncodeToString(raw)
}

func TestGeminiDirectStreamAndNonStreamReplay(t *testing.T) {
	for _, stream := range []bool{true, false} {
		mode := "json"
		if stream {
			mode = "stream"
		}
		t.Run(mode, func(t *testing.T) {
			configureTest(t, "rules: [{auth-indexes: [vtx-1], models: ['gemini-*']}]")
			sigThought := fakeGeminiSig("thought-" + mode)
			sigFC := fakeGeminiSig("fc-" + mode)
			meta := map[string]any{"selected_auth_index": "vtx-1"}

			// Turn 1: initial Gemini direct request.
			req1 := pluginapi.RequestInterceptRequest{
				RequestID:    "gem-1-" + mode,
				CallerScope:  "user-g1",
				Model:        "gemini-4-neon",
				SourceFormat: "gemini",
				ToFormat:     "gemini",
				Stream:       stream,
				Metadata:     meta,
				Body: []byte(`{
					"systemInstruction":{"parts":[{"text":"be helpful"}]},
					"tools":[{"functionDeclarations":[{"name":"search","description":"search web"}]}],
					"contents":[{"role":"user","parts":[{"text":"find docs"}]}]
				}`),
			}
			if out := after(req1); out != nil {
				t.Fatalf("unexpected rewrite on turn 1: %s", out)
			}

			if stream {
				// Direct Gemini SSE stream ends without [DONE]; finalized on MethodRequestComplete.
				chunk(req1.RequestID, []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"plan "}]}}]}`+"\n\n"))
				chunk(req1.RequestID, []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"done","thoughtSignature":"`+sigThought+`"}]}}]}`+"\n\n"))
				chunk(req1.RequestID, []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"search","args":{"q":"a"}},"thoughtSignature":"`+sigFC+`"},{"functionCall":{"name":"search","args":{"q":"b"}}}]},"finishReason":"STOP"}]}`+"\n\n"))
				completeRequest(req1.RequestID)
			} else {
				resp := `{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"plan done","thoughtSignature":"` + sigThought + `"},{"functionCall":{"name":"search","args":{"q":"a"}},"thoughtSignature":"` + sigFC + `"},{"functionCall":{"name":"search","args":{"q":"b"}}}]},"finishReason":"STOP"}]}`
				capture(req1.RequestID, []byte(resp), false)
			}

			// Turn 2: client stripped thought parts and signatures, and assigned live functionCall IDs.
			req2 := req1
			req2.RequestID = "gem-2-" + mode
			req2.Body = []byte(`{
				"systemInstruction":{"parts":[{"text":"be helpful"}]},
				"tools":[{"functionDeclarations":[{"name":"search","description":"search web"}]}],
				"contents":[
					{"role":"user","parts":[{"text":"find docs"}]},
					{"role":"model","parts":[{"functionCall":{"id":"live-1","name":"search","args":{"q":"a"}}},{"functionCall":{"id":"live-2","name":"search","args":{"q":"b"}}}]},
					{"role":"user","parts":[{"functionResponse":{"id":"live-1","name":"search","response":{"ok":1}}},{"functionResponse":{"id":"live-2","name":"search","response":{"ok":2}}}]}
				]
			}`)
			got := after(req2)
			if len(got) == 0 {
				t.Fatal("expected cached Gemini signature restore on turn 2")
			}
			var decoded struct {
				Contents []struct {
					Role  string `json:"role"`
					Parts []obj  `json:"parts"`
				} `json:"contents"`
			}
			if err := json.Unmarshal(got, &decoded); err != nil {
				t.Fatalf("unmarshal restored body: %v", err)
			}
			modelParts := decoded.Contents[1].Parts
			if len(modelParts) != 3 {
				t.Fatalf("expected 3 restored parts (1 thought + 2 functionCalls), got %d: %s", len(modelParts), got)
			}
			if modelParts[0]["thought"] != true || modelParts[0]["thoughtSignature"] != sigThought || modelParts[0]["text"] != "plan done" {
				t.Fatalf("leading thought not restored accurately: %#v", modelParts[0])
			}
			fc1, _ := modelParts[1]["functionCall"].(obj)
			if modelParts[1]["thoughtSignature"] != sigFC || fc1["id"] != "live-1" {
				t.Fatalf("first functionCall should restore sigFC and preserve live-1 id: %#v", modelParts[1])
			}
			fc2, _ := modelParts[2]["functionCall"].(obj)
			if _, hasSig := modelParts[2]["thoughtSignature"]; hasSig || fc2["id"] != "live-2" {
				t.Fatalf("sibling functionCall must stay unsigned and keep live-2 id: %#v", modelParts[2])
			}

			// Turn 3: systemInstruction drifted -> per-turn fallback (byTurn) must still restore!
			req3 := req2
			req3.RequestID = "gem-3-" + mode
			req3.Body = bytes.Replace(req2.Body, []byte(`"be helpful"`), []byte(`"system drifted"`), 1)
			got3 := after(req3)
			if !bytes.Contains(got3, []byte(sigFC)) || !bytes.Contains(got3, []byte(sigThought)) {
				t.Fatalf("expected byTurn fallback after system drift, got %s", got3)
			}
		})
	}
}

func TestClaudeClientToGeminiTranslatedReplay(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [vtx-prod], models: ['gemini-4-*']}]")
	sigFC := fakeGeminiSig("vertex-translated-fc")
	meta := map[string]any{"selected_auth_index": "vtx-prod"}

	// Turn 1: Claude client sends request with a server tool (no input_schema) and a real function tool (no description).
	req1 := pluginapi.RequestInterceptRequest{
		RequestID:    "c2g-1",
		CallerScope:  "user-c2g",
		Model:        "gemini-4-neon",
		SourceFormat: "claude",
		ToFormat:     "gemini",
		Stream:       true,
		Metadata:     meta,
		Body: []byte(`{
			"tools":[
				{"type":"web_search_20250305","name":"web_search"},
				{"name":"read_file","input_schema":{"type":"object","properties":{"path":{"type":"string"}}}}
			],
			"messages":[{"role":"user","content":"read a.txt"}]
		}`),
	}
	tagged := after(req1)
	if len(tagged) == 0 || !bytes.Contains(tagged, []byte("[rsc:")) {
		t.Fatalf("expected ticket attached to claude tool with input_schema, got %s", tagged)
	}
	var parsedSrc struct {
		Tools []obj `json:"tools"`
	}
	if err := json.Unmarshal(tagged, &parsedSrc); err != nil {
		t.Fatalf("parse tagged source: %v", err)
	}
	if _, hasDesc := parsedSrc.Tools[0]["description"]; hasDesc {
		t.Fatalf("server tool without input_schema should not be tagged: %s", tagged)
	}
	descJSON, _ := json.Marshal(parsedSrc.Tools[1]["description"])

	// CPA translates claude -> gemini and calls MethodRequestNormalize.
	translatedBody1 := []byte(`{
		"tools":[{"functionDeclarations":[{"name":"read_file","description":` + string(descJSON) + `,"parametersJsonSchema":{"type":"object"}}]}],
		"contents":[{"role":"user","parts":[{"text":"read a.txt"}]}]
	}`)
	clean1 := normalize(pluginapi.RequestTransformRequest{
		FromFormat: "claude",
		ToFormat:   "gemini",
		Model:      "gemini-4-neon",
		Body:       translatedBody1,
	})
	if len(clean1) == 0 || bytes.Contains(clean1, []byte("[rsc:")) || bytes.Contains(clean1, []byte(`"description"`)) {
		t.Fatalf("ticket must be stripped and absent description restored: %s", clean1)
	}

	// CPA streams raw Gemini JSON frames (without "data:" prefix) + [DONE] via ResponseNormalizeBefore.
	frames := [][]byte{
		[]byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read_file","args":{"path":"a.txt"}},"thoughtSignature":"` + sigFC + `"}]},"finishReason":"STOP"}]}`),
		[]byte(`[DONE]`),
	}
	for _, f := range frames {
		raw, _ := json.Marshal(pluginapi.ResponseTransformRequest{
			FromFormat:      "gemini",
			ToFormat:        "claude",
			Model:           "gemini-4-neon",
			Stream:          true,
			OriginalRequest: tagged,
			Body:            f,
		})
		if err := observeRaw(raw); err != nil {
			t.Fatalf("observeRaw err: %v", err)
		}
	}

	// Turn 2: Claude client replays tool_use without signature; CPA injects skip_thought_signature_validator
	// during claude->gemini translation. Our normalize() must upgrade it back to the exact real Vertex sigFC!
	req2 := req1
	req2.RequestID = "c2g-2"
	tagged2 := after(req2)
	var parsedSrc2 struct {
		Tools []obj `json:"tools"`
	}
	_ = json.Unmarshal(tagged2, &parsedSrc2)
	descJSON2, _ := json.Marshal(parsedSrc2.Tools[1]["description"])

	translatedBody2 := []byte(`{
		"tools":[{"functionDeclarations":[{"name":"read_file","description":` + string(descJSON2) + `,"parametersJsonSchema":{"type":"object"}}]}],
		"contents":[
			{"role":"user","parts":[{"text":"read a.txt"}]},
			{"role":"model","parts":[{"functionCall":{"id":"toolu_synth_1","name":"read_file","args":{"path":"a.txt"}},"thoughtSignature":"skip_thought_signature_validator"}]},
			{"role":"user","parts":[{"functionResponse":{"id":"toolu_synth_1","name":"read_file","response":{"content":"hello"}}}]}
		]
	}`)
	restored := normalize(pluginapi.RequestTransformRequest{
		FromFormat: "claude",
		ToFormat:   "gemini",
		Model:      "gemini-4-neon",
		Body:       translatedBody2,
	})
	if !bytes.Contains(restored, []byte(sigFC)) || bytes.Contains(restored, []byte(geminiBypassSentinel)) {
		t.Fatalf("expected real Vertex signature restored in place of bypass sentinel, got %s", restored)
	}
	if !bytes.Contains(restored, []byte(`"id":"toolu_synth_1"`)) {
		t.Fatalf("expected live synthetic functionCall id preserved, got %s", restored)
	}
}

func TestCrossProtocolClaudeToVertexAutoAndStrictFallback(t *testing.T) {
	// 1. AUTO mode: capture on CLAUDE bridge -> switch mid-session to VERTEX -> foreign sig scrubbed automatically.
	configureTest(t, `
cross-protocol-fallback: auto
rules:
  - auth-indexes: [claude-relay]
    models: ['gemini-4-neon-cc-*']
  - auth-indexes: [vertex-prod]
    models: ['gemini-4-neon']
`)
	_ = callManagement(t, http.MethodPost, "/v0/management/plugins/relay-signature-compat/diagnostics/reset")

	bridgeSig := fakeGeminiSig("from-anthropic-genai-bridge")
	vertexSig := fakeGeminiSig("from-native-vertex")

	// Turn 1 on CLAUDE relay captures bridgeSig into saved + sigOwner{claude-relay, claude}.
	rClaude := pluginapi.RequestInterceptRequest{
		RequestID:    "switch-c1",
		CallerScope:  "user-switch",
		Model:        "gemini-4-neon-cc-any",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Metadata:     map[string]any{"selected_auth_index": "claude-relay"},
		Body:         []byte(`{"messages":[{"role":"user","content":"go"}]}`),
	}
	after(rClaude)
	capture("switch-c1", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"step 1","signature":"`+bridgeSig+`"},{"type":"tool_use","id":"call_1","name":"search","input":{"q":"x"}}]}`), false)

	// Turn 2: user switches to VERTEX while carrying bridgeSig in history (both empty thought carrier & functionCall + sibling)!
	rVertex := pluginapi.RequestInterceptRequest{
		RequestID:    "switch-v2",
		CallerScope:  "user-switch",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vertex-prod"},
		Body: []byte(`{
			"contents":[
				{"role":"user","parts":[{"text":"go"}]},
				{"role":"model","parts":[
					{"thought":true,"text":"","thoughtSignature":"` + bridgeSig + `"},
					{"functionCall":{"name":"search","args":{"q":"x"}},"thoughtSignature":"` + bridgeSig + `"},
					{"functionCall":{"name":"search","args":{"q":"y"}},"thoughtSignature":"` + bridgeSig + `"}
				]},
				{"role":"user","parts":[
					{"functionResponse":{"name":"search","response":{"r":1}}},
					{"functionResponse":{"name":"search","response":{"r":2}}}
				]}
			]
		}`),
	}
	scrubbed := after(rVertex)
	if len(scrubbed) == 0 {
		t.Fatal("expected foreign Claude-relay signature scrubbed on switch to Vertex")
	}
	if bytes.Contains(scrubbed, []byte(bridgeSig)) {
		t.Fatalf("foreign bridgeSig leaked to Vertex: %s", scrubbed)
	}
	var dec struct {
		Contents []struct {
			Parts []obj `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(scrubbed, &dec); err != nil {
		t.Fatalf("unmarshal scrubbed Vertex body: %v", err)
	}
	parts := dec.Contents[1].Parts
	if len(parts) != 2 {
		t.Fatalf("empty foreign thought carrier should be dropped, leaving 2 functionCalls; got %d: %s", len(parts), scrubbed)
	}
	if parts[0]["thoughtSignature"] != geminiBypassSentinel {
		t.Fatalf("first functionCall should carry skip_thought_signature_validator, got %#v", parts[0])
	}
	if _, hasSibSig := parts[1]["thoughtSignature"]; hasSibSig {
		t.Fatalf("sibling functionCall must not carry signature after scrub: %#v", parts[1])
	}

	// Vertex succeeds and returns native vertexSig.
	capture("switch-v2", []byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read","args":{"p":"a"}},"thoughtSignature":"`+vertexSig+`"}]},"finishReason":"STOP"}]}`), false)

	// Turn 3 stays on VERTEX: native vertexSig MUST be preserved (NOT scrubbed!).
	rVertex3 := rVertex
	rVertex3.RequestID = "switch-v3"
	rVertex3.Body = []byte(`{
		"contents":[
			{"role":"user","parts":[{"text":"fresh"}]},
			{"role":"model","parts":[{"functionCall":{"name":"read","args":{"p":"a"}},"thoughtSignature":"` + vertexSig + `"}]},
			{"role":"user","parts":[{"functionResponse":{"name":"read","response":{"ok":true}}}]}
		]
	}`)
	if got3 := after(rVertex3); bytes.Contains(got3, []byte(geminiBypassSentinel)) {
		t.Fatalf("native Vertex signature must NOT be downgraded to bypass sentinel: %s", got3)
	}

	// Verify cross_protocol_fallback counter incremented.
	mu.Lock()
	fbCount := eventCounts["cross_protocol_fallback"]
	mu.Unlock()
	if fbCount == 0 {
		t.Fatal("expected cross_protocol_fallback event counter > 0")
	}

	// 2. STRICT mode: cold-start rescue (empty sigOwner!) still scrubs unverified pre-install foreign signature!
	configureTest(t, `
cross-protocol-fallback: strict
rules:
  - auth-indexes: [vertex-prod]
    models: ['gemini-4-neon']
`)
	coldBridgeSig := fakeGeminiSig("pre-install-unknown-bridge-sig")
	rCold := rVertex
	rCold.RequestID = "cold-strict-1"
	rCold.Body = []byte(`{
		"contents":[
			{"role":"user","parts":[{"text":"resume 207k session"}]},
			{"role":"model","parts":[{"functionCall":{"name":"search","args":{"q":"old"}},"thoughtSignature":"` + coldBridgeSig + `"}]},
			{"role":"user","parts":[{"functionResponse":{"name":"search","response":{"r":1}}}]}
		]
	}`)
	gotStrict := after(rCold)
	if len(gotStrict) == 0 || bytes.Contains(gotStrict, []byte(coldBridgeSig)) || !bytes.Contains(gotStrict, []byte(geminiBypassSentinel)) {
		t.Fatalf("strict mode must scrub unproven cold-start signature to bypass sentinel, got %s", gotStrict)
	}
	// Capture native Vertex response in strict mode -> next turn preserves it because sigOwner now proves it local!
	capture("cold-strict-1", []byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"search","args":{"q":"new"}},"thoughtSignature":"`+vertexSig+`"}]},"finishReason":"STOP"}]}`), false)
	rCold2 := rVertex
	rCold2.RequestID = "cold-strict-2"
	rCold2.Body = []byte(`{
		"contents":[
			{"role":"user","parts":[{"text":"other prefix"}]},
			{"role":"model","parts":[{"functionCall":{"name":"search","args":{"q":"new"}},"thoughtSignature":"` + vertexSig + `"}]},
			{"role":"user","parts":[{"functionResponse":{"name":"search","response":{"r":2}}}]}
		]
	}`)
	if gotStrict2 := after(rCold2); bytes.Contains(gotStrict2, []byte(geminiBypassSentinel)) {
		t.Fatalf("strict mode must preserve proven-local Vertex signature: %s", gotStrict2)
	}

	// 3. OFF mode: never scrubs foreign signatures.
	configureTest(t, `
cross-protocol-fallback: off
rules:
  - auth-indexes: [vertex-prod]
    models: ['gemini-4-neon']
`)
	if gotOff := after(rCold); gotOff != nil {
		t.Fatalf("off mode must not rewrite uncached request, got %s", gotOff)
	}
}

func TestCrossProtocolVertexToClaudeReverseFallback(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: auto
rules:
  - auth-indexes: [claude-native]
    models: ['claude-*']
  - auth-indexes: [claude-gemini-relay]
    models: ['gemini-4-neon-cc-*']
  - auth-indexes: [vertex-prod]
    models: ['gemini-4-neon']
`)
	vertexSig := fakeGeminiSig("reverse-vertex-sig")

	// Capture vertexSig on VERTEX.
	rV := pluginapi.RequestInterceptRequest{
		RequestID:    "rev-v1",
		CallerScope:  "user-rev",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vertex-prod"},
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
	}
	after(rV)
	capture("rev-v1", []byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{}},"thoughtSignature":"`+vertexSig+`"}]},"finishReason":"STOP"}]}`), false)

	foreignBody := []byte(`{
		"messages":[
			{"role":"user","content":"hi"},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"from vertex","signature":"` + vertexSig + `"},
				{"type":"thinking","thinking":"","signature":"skip_thought_signature_validator"},
				{"type":"tool_use","id":"call_1","name":"lookup","input":{}}
			]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok"}]}
		]
	}`)

	// 1. Switch back to native Anthropic Claude (claude-*): both foreign Vertex sig and Gemini bypass sentinel are stripped.
	rNativeClaude := pluginapi.RequestInterceptRequest{
		RequestID:    "rev-c2-native",
		CallerScope:  "user-rev",
		Model:        "claude-sonnet-4-5",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Metadata:     map[string]any{"selected_auth_index": "claude-native"},
		Body:         foreignBody,
	}
	cleanedNative := after(rNativeClaude)
	if len(cleanedNative) == 0 {
		t.Fatal("expected foreign Vertex/sentinel thinking blocks scrubbed on switch to native Claude")
	}
	if bytes.Contains(cleanedNative, []byte(vertexSig)) || bytes.Contains(cleanedNative, []byte(geminiBypassSentinel)) {
		t.Fatalf("foreign thinking blocks leaked to native Claude: %s", cleanedNative)
	}
	if !bytes.Contains(cleanedNative, []byte(`"type":"tool_use"`)) {
		t.Fatalf("visible tool_use block must be preserved: %s", cleanedNative)
	}

	// 2. Switch back to Gemini-backed Claude relay (gemini-4-neon-cc-*): foreign Vertex sig is scrubbed,
	// while a single leading skip_thought_signature_validator thinking block is retained to prevent
	// Upstream HTTP 400: Function call is missing a thought_signature.
	rGeminiClaudeRelay := pluginapi.RequestInterceptRequest{
		RequestID:    "rev-c2-gem-relay",
		CallerScope:  "user-rev",
		Model:        "gemini-4-neon-cc-any",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Metadata:     map[string]any{"selected_auth_index": "claude-gemini-relay"},
		Body:         foreignBody,
	}
	cleanedRelay := after(rGeminiClaudeRelay)
	if len(cleanedRelay) == 0 {
		t.Fatal("expected foreign Vertex thinking block scrubbed on switch to Gemini-backed Claude relay")
	}
	if bytes.Contains(cleanedRelay, []byte(vertexSig)) {
		t.Fatalf("foreign Vertex signature leaked to Gemini-backed Claude relay: %s", cleanedRelay)
	}
	if bytes.Count(cleanedRelay, []byte(geminiBypassSentinel)) != 1 {
		t.Fatalf("expected exactly 1 leading bypass sentinel on Gemini-backed Claude relay tool turn, got: %s", cleanedRelay)
	}
	if !bytes.Contains(cleanedRelay, []byte(`"type":"tool_use"`)) {
		t.Fatalf("visible tool_use block must be preserved: %s", cleanedRelay)
	}
}

func TestGeminiPartialArgsProvenanceMalformedFinishAndToollessFallback(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: strict
rules:
  - auth-indexes: [claude-relay, vertex-prod]
    models: ['*']
`)
	partialSig := fakeGeminiSig("vertex-partial-args-sig")
	malformedSig := fakeGeminiSig("vertex-malformed-sig")

	// 1. Vertex streaming functionCall with partialArgs still records sigOwner so strict mode trusts it!
	rPartial := pluginapi.RequestInterceptRequest{
		RequestID:    "pa-1",
		CallerScope:  "u-pa",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Stream:       true,
		Metadata:     map[string]any{"selected_auth_index": "vertex-prod"},
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"write"}]}]}`),
	}
	after(rPartial)
	chunk("pa-1", []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"write_file","partialArgs":[{"jsonPath":"$.path","stringValue":"a.go"}],"willContinue":true},"thoughtSignature":"`+partialSig+`"}]},"finishReason":"STOP"}]}`+"\n\n"))
	completeRequest("pa-1")

	mu.Lock()
	cls := classifySigLocked(partialSig, "vertex-prod", targetFormatGemini, "gemini-4-neon", time.Now())
	mu.Unlock()
	if cls != sigClassLocal {
		t.Fatalf("partialArgs thoughtSignature should be recorded in sigOwner as local, got %v", cls)
	}

	// 2. MALFORMED_FUNCTION_CALL must NOT be cached or recorded in sigOwner.
	rMal := rPartial
	rMal.RequestID = "mal-1"
	rMal.Stream = false
	after(rMal)
	capture("mal-1", []byte(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"bad","args":{}},"thoughtSignature":"`+malformedSig+`"}]},"finishReason":"MALFORMED_FUNCTION_CALL"}]}`), false)
	mu.Lock()
	_, malRecorded := sigOwner[sigDigest(malformedSig)]
	mu.Unlock()
	if malRecorded {
		t.Fatal("MALFORMED_FUNCTION_CALL signature must not be cached")
	}

	// 3. Tool-less Claude -> Gemini switch scrubs foreign thinking block in after() safety net.
	foreignSig := fakeGeminiSig("toolless-foreign")
	rToolless := pluginapi.RequestInterceptRequest{
		RequestID:    "toolless-1",
		CallerScope:  "u-pa",
		Model:        "gemini-4-neon",
		SourceFormat: "claude",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vertex-prod"},
		Body: []byte(`{
			"messages":[
				{"role":"user","content":"hi"},
				{"role":"assistant","content":[{"type":"thinking","thinking":"old","signature":"` + foreignSig + `"},{"type":"text","text":"answer"}]},
				{"role":"user","content":"next"}
			]
		}`),
	}
	gotToolless := after(rToolless)
	if len(gotToolless) == 0 || bytes.Contains(gotToolless, []byte(foreignSig)) || !bytes.Contains(gotToolless, []byte(`"text":"answer"`)) {
		t.Fatalf("expected tool-less Claude->Gemini safety net to scrub foreign thinking block, got %s", gotToolless)
	}
}

func TestManagementDualProtocolCredentialsAndFallbackConfig(t *testing.T) {
	// Invalid cross-protocol-fallback value must be rejected.
	var badCfg config
	if _, err := badCfg.parseRules([]byte("cross-protocol-fallback: invalid\n")); err == nil {
		t.Fatal("expected invalid cross-protocol-fallback mode to be rejected")
	}

	origModels, origFiles := fetchHostAuthModels, fetchHostAuthFiles
	fetchHostAuthModels = func() ([]pluginapi.HostAuthModels, error) {
		return []pluginapi.HostAuthModels{
			{AuthIndex: "idx-claude", Provider: "claude", ID: "claude:apikey:1", Models: []string{"gemini-4-neon-cc-any"}},
			{AuthIndex: "idx-vertex", Provider: "vertex", ID: "vertex:sa:1", Models: []string{"gemini-4-neon"}},
			{AuthIndex: "idx-gemini", Provider: "gemini", ID: "gemini:apikey:1", Models: []string{"gemini-3.8-flash"}},
			{AuthIndex: "idx-codex", Provider: "codex", ID: "codex:oauth:1", Models: []string{"gpt-6-luna"}},
		}, nil
	}
	fetchHostAuthFiles = func() ([]pluginapi.HostAuthFileEntry, error) {
		return []pluginapi.HostAuthFileEntry{
			{AuthIndex: "idx-vertex", Provider: "vertex", AccountType: "service_account", Name: "vertex-prod.json", Status: "active"},
		}, nil
	}
	t.Cleanup(func() {
		fetchHostAuthModels = origModels
		fetchHostAuthFiles = origFiles
	})

	configureTest(t, `
cross-protocol-fallback: strict
rules:
  - auth-indexes: [idx-claude, idx-vertex, idx-gemini]
    models: ['*']
`)
	resp := callManagement(t, http.MethodGet, "/v0/management/plugins/relay-signature-compat/status")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status HTTP %d: %s", resp.StatusCode, resp.Body)
	}
	var st statusResponse
	if err := json.Unmarshal(resp.Body, &st); err != nil {
		t.Fatalf("decode statusResponse: %v", err)
	}
	if st.Version != "0.3.16" {
		t.Fatalf("expected version 0.3.16, got %q", st.Version)
	}
	if st.Config.CrossProtocolFallback != "strict" {
		t.Fatalf("expected cross_protocol_fallback=strict, got %q", st.Config.CrossProtocolFallback)
	}
	if st.Runtime.SigOwnerCap != maxSigOwnerEntries {
		t.Fatalf("expected sig_owner_cap=%d, got %d", maxSigOwnerEntries, st.Runtime.SigOwnerCap)
	}
	if len(st.Credentials) != 3 {
		t.Fatalf("expected 3 supported credentials (claude/vertex/gemini), got %d: %+v", len(st.Credentials), st.Credentials)
	}
	for _, w := range st.Warnings {
		if w.Code == "unsupported_auth_index" || w.Code == "orphaned_auth_index" {
			t.Fatalf("vertex/gemini/claude rules must not trigger warning: %+v", w)
		}
	}

	// Adding a codex auth-index must emit unsupported_auth_index warning.
	configureTest(t, "rules: [{auth-indexes: [idx-codex], models: ['*']}]")
	resp2 := callManagement(t, http.MethodGet, "/v0/management/plugins/relay-signature-compat/status")
	var st2 statusResponse
	_ = json.Unmarshal(resp2.Body, &st2)
	foundUnsupported := false
	for _, w := range st2.Warnings {
		if w.Code == "unsupported_auth_index" && strings.Contains(w.Detail, "idx-codex") {
			foundUnsupported = true
		}
	}
	if !foundUnsupported {
		t.Fatalf("expected unsupported_auth_index warning for codex, got %+v", st2.Warnings)
	}
}
