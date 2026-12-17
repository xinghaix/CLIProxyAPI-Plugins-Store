package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// P0-01: Gemini byTurn must NEVER leak thinking/signatures across different conversations
// (neither for identical plain-text turns nor for identical tool calls under a different user prompt).
func TestGeminiNoCrossConversationTextOrToolReplay(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: off
rules:
  - auth-indexes: [vtx-1]
    models: ['gemini-4-neon']
`)
	meta := map[string]any{"selected_auth_index": "vtx-1"}
	secretTextSig := fakeGeminiSig("session-a-secret-text")
	secretToolSig := fakeGeminiSig("session-a-secret-tool")

	// Session A: plain-text signed turn ("OK")
	reqA1 := pluginapi.RequestInterceptRequest{
		RequestID:    "iso-a1",
		CallerScope:  "shared-api-key",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     meta,
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"secret question A"}]}]}`),
	}
	after(reqA1)
	capture("iso-a1", []byte(`{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"SECRET THOUGHT A"},{"text":"OK","thoughtSignature":"`+secretTextSig+`"}]},"finishReason":"STOP"}]}`), false)

	// Session B (different user prompt, same CallerScope, same visible reply "OK"): MUST NOT restore Session A's thought/sig!
	reqB1 := reqA1
	reqB1.RequestID = "iso-b1"
	reqB1.Body = []byte(`{
		"contents":[
			{"role":"user","parts":[{"text":"unrelated question B"}]},
			{"role":"model","parts":[{"text":"OK"}]},
			{"role":"user","parts":[{"text":"continue B"}]}
		]
	}`)
	if got := after(reqB1); bytes.Contains(got, []byte("SECRET THOUGHT A")) || bytes.Contains(got, []byte(secretTextSig)) {
		t.Fatalf("cross-conversation plain-text thinking leak into Session B: %s", got)
	}

	// Session A: tool turn (list_files ".")
	reqA2 := reqA1
	reqA2.RequestID = "iso-a2"
	reqA2.Body = []byte(`{"contents":[{"role":"user","parts":[{"text":"inspect repo alpha"}]}]}`)
	after(reqA2)
	capture("iso-a2", []byte(`{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"SECRET TOOL THOUGHT A"},{"functionCall":{"name":"list_files","args":{"path":"."}},"thoughtSignature":"`+secretToolSig+`"}]},"finishReason":"STOP"}]}`), false)

	// Session B (different user prompt, identical tool call list_files(".")): MUST NOT hit byTurn!
	reqB2 := reqA1
	reqB2.RequestID = "iso-b2"
	reqB2.Body = []byte(`{
		"contents":[
			{"role":"user","parts":[{"text":"inspect repo beta"}]},
			{"role":"model","parts":[{"functionCall":{"name":"list_files","args":{"path":"."}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"list_files","response":{"files":[]}}}]}
		]
	}`)
	if got := after(reqB2); bytes.Contains(got, []byte("SECRET TOOL THOUGHT A")) || bytes.Contains(got, []byte(secretToolSig)) {
		t.Fatalf("cross-conversation tool thinking leak into Session B: %s", got)
	}

	// Session A with drifted systemInstruction (SAME user prompt!): anchored byTurn MUST STILL HIT!
	reqA2Drift := reqA1
	reqA2Drift.RequestID = "iso-a2-drift"
	reqA2Drift.Body = []byte(`{
		"systemInstruction":{"parts":[{"text":"drifted system"}]},
		"contents":[
			{"role":"user","parts":[{"text":"inspect repo alpha"}]},
			{"role":"model","parts":[{"functionCall":{"name":"list_files","args":{"path":"."}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"list_files","response":{"files":[]}}}]}
		]
	}`)
	if got := after(reqA2Drift); !bytes.Contains(got, []byte(secretToolSig)) {
		t.Fatalf("same-conversation drifted systemInstruction should still hit anchored byTurn, got %s", got)
	}
}

// P0-02: Hybrid parts with thought:true + functionCall must NEVER be dropped or cached as LeadingThoughts.
func TestGeminiThoughtFlagNeverDropsOrCachesFunctionCall(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: strict
rules:
  - auth-indexes: [vtx-1]
    models: ['gemini-4-neon']
`)
	foreignSig := fakeGeminiSig("hybrid-foreign")
	req := pluginapi.RequestInterceptRequest{
		RequestID:    "hybrid-1",
		CallerScope:  "u-hybrid",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vtx-1"},
		Body: []byte(`{
			"contents":[
				{"role":"user","parts":[{"text":"run"}]},
				{"role":"model","parts":[{"thought":true,"functionCall":{"name":"lookup","args":{"k":"v"}},"thoughtSignature":"` + foreignSig + `"}]},
				{"role":"user","parts":[{"functionResponse":{"name":"lookup","response":{"ok":1}}}]}
			]
		}`),
	}
	got := after(req)
	if len(got) == 0 || !bytes.Contains(got, []byte(`"lookup"`)) || !bytes.Contains(got, []byte(geminiBypassSentinel)) || bytes.Contains(got, []byte(foreignSig)) {
		t.Fatalf("hybrid thought+functionCall must keep functionCall and replace foreign sig with sentinel, got %s", got)
	}

	// Capture path: hybrid part must NOT land in LeadingThoughts.
	savedTurn, vis, _, _, _ := extractGeminiTurnFromParts([]any{
		obj{"thought": true, "functionCall": obj{"name": "lookup", "args": obj{}}, "thoughtSignature": fakeGeminiSig("hybrid-cap")},
	})
	if len(savedTurn.LeadingThoughts) != 0 {
		t.Fatalf("functionCall must never be classified into LeadingThoughts: %+v", savedTurn.LeadingThoughts)
	}
	if len(vis) != 1 || savedTurn.FirstFuncSig == "" {
		t.Fatalf("expected hybrid functionCall in visible parts with FirstFuncSig, got vis=%d sig=%q", len(vis), savedTurn.FirstFuncSig)
	}
}

// P1-01: Claude text-only thinking responses (stream & non-stream end_turn) must record sigOwner
// so switching to Vertex in auto mode recognizes and scrubs them!
func TestClaudeTextOnlyProvenanceAutoSwitchToVertex(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "non-stream"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			configureTest(t, `
cross-protocol-fallback: auto
rules:
  - auth-indexes: [claude-relay]
    models: ['gemini-4-neon-cc-any']
  - auth-indexes: [vertex-prod]
    models: ['gemini-4-neon']
`)
			textOnlySig := fakeGeminiSig("claude-text-only-" + name)
			rC := pluginapi.RequestInterceptRequest{
				RequestID:    "ctext-1-" + name,
				CallerScope:  "u-ctext",
				Model:        "gemini-4-neon-cc-any",
				SourceFormat: "claude",
				ToFormat:     "claude",
				Stream:       stream,
				Metadata:     map[string]any{"selected_auth_index": "claude-relay"},
				Body:         []byte(`{"messages":[{"role":"user","content":"explain"}]}`),
			}
			after(rC)
			if stream {
				chunk(rC.RequestID, []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"role\":\"assistant\"}}\n\n"))
				chunk(rC.RequestID, []byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"))
				chunk(rC.RequestID, []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"deep\"}}\n\n"))
				chunk(rC.RequestID, []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\""+textOnlySig+"\"}}\n\n"))
				chunk(rC.RequestID, []byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))
				chunk(rC.RequestID, []byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
				chunk(rC.RequestID, []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"done\"}}\n\n"))
				chunk(rC.RequestID, []byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n"))
				chunk(rC.RequestID, []byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
			} else {
				capture(rC.RequestID, []byte(`{"type":"message","role":"assistant","stop_reason":"end_turn","content":[{"type":"thinking","thinking":"deep","signature":"`+textOnlySig+`"},{"type":"text","text":"done"}]}`), false)
			}

			// Switch to Vertex in AUTO mode carrying textOnlySig: must be recognized as KnownForeign & scrubbed!
			rV := pluginapi.RequestInterceptRequest{
				RequestID:    "ctext-v2-" + name,
				CallerScope:  "u-ctext",
				Model:        "gemini-4-neon",
				SourceFormat: "gemini",
				ToFormat:     "gemini",
				Metadata:     map[string]any{"selected_auth_index": "vertex-prod"},
				Body: []byte(`{
					"contents":[
						{"role":"user","parts":[{"text":"explain"}]},
						{"role":"model","parts":[{"thought":true,"text":"deep","thoughtSignature":"` + textOnlySig + `"},{"text":"done"}]},
						{"role":"user","parts":[{"text":"follow up"}]}
					]
				}`),
			}
			got := after(rV)
			if len(got) == 0 || bytes.Contains(got, []byte(textOnlySig)) {
				t.Fatalf("auto mode must scrub Claude text-only thinking signature on Vertex switch, got %s", got)
			}
		})
	}
}

// P1-02: Multi-owner sigOwner must never clobber an earlier credential's ownership.
func TestSigOwnerMultipleCredentialsNoClobber(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [vtx-a, claude-b], models: ['*']}]")
	sharedSig := fakeGeminiSig("shared-owner-sig")
	now := time.Now()
	exp := now.Add(10 * time.Minute)

	mu.Lock()
	recordSigOwnerLocked([]string{sharedSig}, "vtx-a", targetFormatGemini, "gemini-4-neon", exp, now)
	recordSigOwnerLocked([]string{sharedSig}, "claude-b", targetFormatClaude, "gemini-4-neon-cc-any", exp, now)
	clsVtx := classifySigLocked(sharedSig, "vtx-a", targetFormatGemini, now)
	clsClaude := classifySigLocked(sharedSig, "claude-b", targetFormatClaude, now)
	clsOther := classifySigLocked(sharedSig, "vtx-c", targetFormatGemini, now)
	mu.Unlock()

	if clsVtx != sigClassLocal || clsClaude != sigClassLocal || clsOther != sigClassKnownForeign {
		t.Fatalf("unexpected multi-owner classifications: vtx-a=%v claude-b=%v vtx-c=%v", clsVtx, clsClaude, clsOther)
	}
}

// P1-03: Gemini scrubbing must also cover trailing model turns and drop thought-only empty foreign turns.
func TestGeminiStrictTrailingAndThoughtOnlyTurns(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: strict
rules:
  - auth-indexes: [vtx-1]
    models: ['gemini-4-neon']
`)
	s1 := fakeGeminiSig("thought-only-foreign")
	s2 := fakeGeminiSig("trailing-model-foreign")
	req := pluginapi.RequestInterceptRequest{
		RequestID:    "trail-1",
		CallerScope:  "u-trail",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vtx-1"},
		Body: []byte(`{
			"contents":[
				{"role":"user","parts":[{"text":"hi"}]},
				{"role":"model","parts":[{"thought":true,"text":"","thoughtSignature":"` + s1 + `"}]},
				{"role":"user","parts":[{"text":"continue"}]},
				{"role":"model","parts":[{"text":"prefill","thoughtSignature":"` + s2 + `"}]}
			]
		}`),
	}
	got := after(req)
	if len(got) == 0 || bytes.Contains(got, []byte(s1)) || bytes.Contains(got, []byte(s2)) {
		t.Fatalf("trailing and thought-only foreign signatures must be scrubbed, got %s", got)
	}
	var dec struct {
		Contents []obj `json:"contents"`
	}
	if err := json.Unmarshal(got, &dec); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(dec.Contents) != 3 {
		t.Fatalf("expected thought-only foreign model turn dropped (leaving 3 turns), got %d: %s", len(dec.Contents), got)
	}
}

// P1-04 & P1-05: Multiple disjoint call groups reset firstFC state; duplicate/mismatched response IDs fail geminiTurnComplete.
func TestGeminiMultipleCallGroupsAndDuplicateIDs(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: strict
rules:
  - auth-indexes: [vtx-1]
    models: ['gemini-4-neon']
`)
	f1 := fakeGeminiSig("grp-1")
	f2 := fakeGeminiSig("grp-2")
	parts := []any{
		obj{"functionCall": obj{"name": "a", "args": obj{}}, "thoughtSignature": f1},
		obj{"functionCall": obj{"name": "a2", "args": obj{}}, "thoughtSignature": f1},
		obj{"text": "between"},
		obj{"functionCall": obj{"name": "b", "args": obj{}}, "thoughtSignature": f2},
	}
	mu.Lock()
	fb, changed, drop := buildGeminiFallbackPartsLocked(parts, "vtx-1", fallbackModeStrict, time.Now())
	mu.Unlock()
	if !changed || drop || len(fb) != 4 {
		t.Fatalf("unexpected fallback result: changed=%v drop=%v len=%d", changed, drop, len(fb))
	}
	if fb[0].(obj)["thoughtSignature"] != geminiBypassSentinel {
		t.Fatalf("group 1 first call should get bypass sentinel: %#v", fb[0])
	}
	if _, has := fb[1].(obj)["thoughtSignature"]; has {
		t.Fatalf("group 1 sibling call must have sig removed: %#v", fb[1])
	}
	if fb[3].(obj)["thoughtSignature"] != geminiBypassSentinel {
		t.Fatalf("group 2 first call after text reset must get bypass sentinel: %#v", fb[3])
	}

	// Duplicate functionResponse ID must fail geminiTurnComplete.
	modelParts := []any{
		obj{"functionCall": obj{"id": "c1", "name": "f", "args": obj{}}},
		obj{"functionCall": obj{"id": "c2", "name": "f", "args": obj{}}},
	}
	dupResp := []any{
		obj{"functionResponse": obj{"id": "c1", "name": "f", "response": obj{}}},
		obj{"functionResponse": obj{"id": "c1", "name": "f", "response": obj{}}},
	}
	if geminiTurnComplete(modelParts, dupResp) {
		t.Fatal("duplicate functionResponse IDs must not pass geminiTurnComplete")
	}
	mismatchResp := []any{
		obj{"functionResponse": obj{"id": "c1", "name": "other", "response": obj{}}},
		obj{"functionResponse": obj{"id": "c2", "name": "f", "response": obj{}}},
	}
	if geminiTurnComplete(modelParts, mismatchResp) {
		t.Fatal("mismatched functionResponse id->name must not pass geminiTurnComplete")
	}
}

// P1-08: [DONE] without finishReason must abort; completeRequest after timeout must abort; candidate index != 0 ignored.
func TestGeminiDoneWithoutFinishTimeoutAndCandidateIndex(t *testing.T) {
	configureTest(t, `
capture-timeout: 1s
rules:
  - auth-indexes: [vtx-1]
    models: ['gemini-4-neon']
`)
	sigNoFinish := fakeGeminiSig("no-finish")
	sigCand1 := fakeGeminiSig("cand-index-1")

	p := &geminiStreamParser{}
	done, aborted, _ := p.feed([]byte(`{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"name":"f","args":{}},"thoughtSignature":"`+sigNoFinish+`"}]}}]}`), 1<<20, 1<<20)
	if done || aborted {
		t.Fatalf("unexpected status on partial frame: done=%v aborted=%v", done, aborted)
	}
	done, aborted, _ = p.feed([]byte("[DONE]"), 1<<20, 1<<20)
	if done || !aborted {
		t.Fatalf("[DONE] without finishReason must abort, got done=%v aborted=%v", done, aborted)
	}

	// Candidate index 1 must be ignored.
	p2 := &geminiStreamParser{}
	p2.feed([]byte(`{"candidates":[{"index":1,"content":{"parts":[{"text":"wrong","thoughtSignature":"`+sigCand1+`"}]},"finishReason":"STOP"}]}`), 1<<20, 1<<20)
	if p2.sawFinish || len(p2.parts) != 0 {
		t.Fatalf("candidate index 1 must be ignored: sawFinish=%v parts=%d", p2.sawFinish, len(p2.parts))
	}

	// completeRequest after expiry must NOT cache.
	sigExpired := fakeGeminiSig("complete-expired")
	r := pluginapi.RequestInterceptRequest{
		RequestID:    "exp-stream-1",
		CallerScope:  "u-exp",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Stream:       true,
		Metadata:     map[string]any{"selected_auth_index": "vtx-1"},
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
	}
	after(r)
	chunk("exp-stream-1", []byte(`data: {"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"name":"f","args":{}},"thoughtSignature":"`+sigExpired+`"}]},"finishReason":"STOP"}]}`+"\n\n"))
	mu.Lock()
	active["exp-stream-1"].expires = time.Now().Add(-time.Second)
	mu.Unlock()
	completeRequest("exp-stream-1")

	mu.Lock()
	_, exists := sigOwner[sigDigest(sigExpired)]
	mu.Unlock()
	if exists {
		t.Fatal("completeRequest after expiry must not capture or record sigOwner")
	}
}

// P1-09: Leading-thought-only tool turn and multi-signed-text turn record provenance without lossy replay caching.
func TestGeminiLossyOrThoughtOnlyToolNotCached(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [vtx-1], models: ['gemini-4-neon']}]")
	sigLead := fakeGeminiSig("lead-only-tool")
	r := pluginapi.RequestInterceptRequest{
		RequestID:    "lossy-1",
		CallerScope:  "u-lossy",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vtx-1"},
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"go"}]}]}`),
	}
	after(r)
	// Tool turn with signature ONLY on leading thought (no FirstFuncSig).
	capture("lossy-1", []byte(`{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"t","thoughtSignature":"`+sigLead+`"},{"functionCall":{"name":"f","args":{}}}]},"finishReason":"STOP"}]}`), false)

	mu.Lock()
	savedCount := len(saved)
	_, hasProv := sigOwner[sigDigest(sigLead)]
	mu.Unlock()
	if savedCount != 0 || !hasProv {
		t.Fatalf("thought-only tool turn should record provenance without saved replay entry: saved=%d hasProv=%v", savedCount, hasProv)
	}
}

// End-to-end real-world scenario: Claude client -> Claude relay (Turn 1) -> switched to Vertex
// with double NormalizeRequest (matching gemini_vertex_executor.go L882-883) -> Turn 3 Vertex native replay.
func TestClaudeClientSameSessionClaudeToVertexFullTranslatedFlow(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: auto
rules:
  - auth-indexes: [claude-relay]
    models: ['gemini-4-neon-cc-any']
  - auth-indexes: [vertex-prod]
    models: ['gemini-4-neon']
`)
	_ = callManagement(t, http.MethodPost, "/v0/management/plugins/relay-signature-compat/diagnostics/reset")
	bridgeSig := fakeGeminiSig("e2e-bridge-sig")
	vertexSig := fakeGeminiSig("e2e-vertex-sig")

	// Turn 1: Claude client -> Claude relay
	r1 := pluginapi.RequestInterceptRequest{
		RequestID:    "e2e-1",
		CallerScope:  "user-e2e",
		Model:        "gemini-4-neon-cc-any",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Metadata:     map[string]any{"selected_auth_index": "claude-relay"},
		Body:         []byte(`{"tools":[{"name":"web_search","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"q1"}]}`),
	}
	after(r1)
	capture("e2e-1", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t1","signature":"`+bridgeSig+`"},{"type":"tool_use","id":"call_1","name":"web_search","input":{"q":"go"}}]}`), false)

	// Turn 2: Same Claude client switches to Vertex (SourceFormat=claude, ToFormat=gemini)
	r2 := pluginapi.RequestInterceptRequest{
		RequestID:    "e2e-2",
		CallerScope:  "user-e2e",
		Model:        "gemini-4-neon",
		SourceFormat: "claude",
		ToFormat:     "gemini",
		Stream:       true,
		Metadata:     map[string]any{"selected_auth_index": "vertex-prod"},
		Body:         []byte(`{"tools":[{"name":"web_search","description":"search","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"q1"}]}`),
	}
	tagged := after(r2)
	var src struct {
		Tools []obj `json:"tools"`
	}
	_ = json.Unmarshal(tagged, &src)
	descJSON, _ := json.Marshal(src.Tools[0]["description"])

	// Simulate CPA gemini_vertex_executor.go L882-883 calling NormalizeRequest TWICE with the same ticket!
	translated := []byte(`{
		"tools":[{"functionDeclarations":[{"name":"web_search","description":` + string(descJSON) + `}]}],
		"contents":[
			{"role":"user","parts":[{"text":"q1"}]},
			{"role":"model","parts":[{"thought":true,"text":"","thoughtSignature":"` + bridgeSig + `"},{"functionCall":{"id":"call_1","name":"web_search","args":{"q":"go"}},"thoughtSignature":"` + bridgeSig + `"}]},
			{"role":"user","parts":[{"functionResponse":{"id":"call_1","name":"web_search","response":{"res":"ok"}}}]}
		]
	}`)
	norm1 := normalize(pluginapi.RequestTransformRequest{FromFormat: "claude", ToFormat: "gemini", Model: "gemini-4-neon", Body: translated})
	norm2 := normalize(pluginapi.RequestTransformRequest{FromFormat: "claude", ToFormat: "gemini", Model: "gemini-4-neon", Body: translated})
	for i, norm := range [][]byte{norm1, norm2} {
		if bytes.Contains(norm, []byte("[rsc:")) || bytes.Contains(norm, []byte(bridgeSig)) || !bytes.Contains(norm, []byte(geminiBypassSentinel)) {
			t.Fatalf("normalize pass %d failed to strip ticket and scrub foreign bridgeSig: %s", i+1, norm)
		}
	}
	mu.Lock()
	fbCnt := eventCounts["cross_protocol_fallback"]
	trCnt := eventCounts["translated"]
	mu.Unlock()
	if fbCnt != 1 || trCnt != 1 {
		t.Fatalf("double NormalizeRequest must not double-count diagnostics: cross_protocol_fallback=%d translated=%d", fbCnt, trCnt)
	}

	// Vertex responds with native vertexSig via raw stream frames + [DONE].
	for _, f := range [][]byte{
		[]byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"web_search","args":{"q":"go2"}},"thoughtSignature":"` + vertexSig + `"}]},"finishReason":"STOP"}]}`),
		[]byte(`[DONE]`),
	} {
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

	// Verify vertexSig is now proven-local on vertex-prod!
	mu.Lock()
	cls := classifySigLocked(vertexSig, "vertex-prod", targetFormatGemini, time.Now())
	mu.Unlock()
	if cls != sigClassLocal {
		t.Fatalf("captured Vertex signature must be proven local, got %v", cls)
	}
}

// P1-06 & P1-07: Foreign-only assistant turn removed cleanly; inflight saturation still scrubs foreign signatures.
func TestClaudeForeignOnlyTurnDroppedAndInflightOverloadStillScrubs(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: auto
rules:
  - auth-indexes: [claude-relay, vertex-prod]
    models: ['*']
`)
	vSig := fakeGeminiSig("vtx-only-turn")
	now := time.Now()
	mu.Lock()
	recordSigOwnerLocked([]string{vSig}, "vertex-prod", targetFormatGemini, "gemini-4-neon", now.Add(10*time.Minute), now)
	mu.Unlock()

	// Foreign-thinking-only assistant turn must be dropped cleanly instead of leaking vSig!
	rC := pluginapi.RequestInterceptRequest{
		RequestID:    "drop-only-1",
		CallerScope:  "u-drop",
		Model:        "gemini-4-neon-cc-any",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Metadata:     map[string]any{"selected_auth_index": "claude-relay"},
		Body: []byte(`{
			"messages":[
				{"role":"user","content":"hi"},
				{"role":"assistant","content":[{"type":"thinking","thinking":"from vertex","signature":"` + vSig + `"}]},
				{"role":"user","content":"next"}
			]
		}`),
	}
	got := after(rC)
	if len(got) == 0 || bytes.Contains(got, []byte(vSig)) {
		t.Fatalf("foreign-only assistant turn must be dropped cleanly, got %s", got)
	}

	// Fill active attempts to maxActiveAttempts (64) and verify translated claude->gemini STILL scrubs foreign thinking!
	cSig := fakeGeminiSig("claude-overload-sig")
	mu.Lock()
	recordSigOwnerLocked([]string{cSig}, "claude-relay", targetFormatClaude, "gemini-4-neon-cc-any", now.Add(10*time.Minute), now)
	for i := 0; i < maxActiveAttempts; i++ {
		setActiveLocked(fmt.Sprintf("fill-%d", i), &attempt{authID: "claude-relay", model: "m", expires: now.Add(5 * time.Minute)})
	}
	mu.Unlock()

	rOverload := pluginapi.RequestInterceptRequest{
		RequestID:    "overload-scrub-1",
		CallerScope:  "u-over",
		Model:        "gemini-4-neon",
		SourceFormat: "claude",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vertex-prod"},
		Body: []byte(`{
			"tools":[{"name":"search","input_schema":{"type":"object"}}],
			"messages":[
				{"role":"user","content":"hi"},
				{"role":"assistant","content":[{"type":"thinking","thinking":"old","signature":"` + cSig + `"},{"type":"text","text":"ans"}]},
				{"role":"user","content":"next"}
			]
		}`),
	}
	gotOver := after(rOverload)
	if len(gotOver) == 0 || bytes.Contains(gotOver, []byte(cSig)) || bytes.Contains(gotOver, []byte("[rsc:")) {
		t.Fatalf("inflight-saturated claude->gemini must still scrub foreign thinking without leaking ticket, got %s", gotOver)
	}
}

// P2-04: Vertex service_account must have kind=="service_account" instead of "oauth".
func TestManagementServiceAccountKind(t *testing.T) {
	origModels, origFiles := fetchHostAuthModels, fetchHostAuthFiles
	fetchHostAuthModels = func() ([]pluginapi.HostAuthModels, error) {
		return []pluginapi.HostAuthModels{
			{AuthIndex: "idx-vtx-sa", Provider: "vertex", ID: "vertex-prod.json", Models: []string{"gemini-4-neon"}},
		}, nil
	}
	fetchHostAuthFiles = func() ([]pluginapi.HostAuthFileEntry, error) {
		return []pluginapi.HostAuthFileEntry{
			{AuthIndex: "idx-vtx-sa", Provider: "vertex", AccountType: "service_account", Name: "vertex-prod.json", Status: "active"},
		}, nil
	}
	t.Cleanup(func() {
		fetchHostAuthModels = origModels
		fetchHostAuthFiles = origFiles
	})

	configureTest(t, "rules: [{auth-indexes: [idx-vtx-sa], models: ['*']}]")
	resp := callManagement(t, http.MethodGet, "/v0/management/plugins/relay-signature-compat/status")
	var st statusResponse
	if err := json.Unmarshal(resp.Body, &st); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(st.Credentials) != 1 || st.Credentials[0].Kind != "service_account" {
		t.Fatalf("expected Vertex service_account kind, got %+v", st.Credentials)
	}
}
