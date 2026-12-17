package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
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
	clsVtx := classifySigLocked(sharedSig, "vtx-a", targetFormatGemini, "gemini-4-neon", now)
	clsClaude := classifySigLocked(sharedSig, "claude-b", targetFormatClaude, "gemini-4-neon-cc-any", now)
	clsOther := classifySigLocked(sharedSig, "vtx-c", targetFormatGemini, "gemini-4-neon", now)
	clsDiffModel := classifySigLocked(sharedSig, "vtx-a", targetFormatGemini, "gemini-3.8-flash", now)
	mu.Unlock()

	if clsVtx != sigClassLocal || clsClaude != sigClassLocal || clsOther != sigClassKnownForeign || clsDiffModel != sigClassKnownForeign {
		t.Fatalf("unexpected multi-owner classifications: vtx-a=%v claude-b=%v vtx-c=%v diff-model=%v", clsVtx, clsClaude, clsOther, clsDiffModel)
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
	fb, changed, drop := buildGeminiFallbackPartsLocked(parts, "vtx-1", "gemini-4-neon", fallbackModeStrict, time.Now())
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
	cls := classifySigLocked(vertexSig, "vertex-prod", targetFormatGemini, "gemini-4-neon", time.Now())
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

// P0-R01: Same first user prompt + same recent user prompt + same tool call,
// but DIFFERENT middle conversation history -> MUST NOT hit byTurn!
func TestGeminiSameAnchorsDifferentHistoryNoReplay(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: off
rules:
  - auth-indexes: [vtx-1]
    models: ['gemini-4-neon']
`)
	meta := map[string]any{"selected_auth_index": "vtx-1"}
	secretSig := fakeGeminiSig("middle-history-secret")

	// Session A: u1("start") -> m1("middle A") -> u2("next") -> captures tool call
	reqA := pluginapi.RequestInterceptRequest{
		RequestID:    "mid-a",
		CallerScope:  "shared-caller",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     meta,
		Body: []byte(`{
			"contents":[
				{"role":"user","parts":[{"text":"start"}]},
				{"role":"model","parts":[{"text":"middle A"}]},
				{"role":"user","parts":[{"text":"next"}]}
			]
		}`),
	}
	after(reqA)
	capture("mid-a", []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"thought":true,"text":"SECRET MIDDLE A"},{"functionCall":{"name":"list_files","args":{"path":"."}},"thoughtSignature":"`+secretSig+`"}]},"finishReason":"STOP"}]}`), false)

	// Session B: IDENTICAL first user ("start"), IDENTICAL recent user ("next"), IDENTICAL tool call,
	// ONLY middle turn differs ("middle B") -> MUST NOT hit byTurn!
	reqB := reqA
	reqB.RequestID = "mid-b"
	reqB.Body = []byte(`{
		"contents":[
			{"role":"user","parts":[{"text":"start"}]},
			{"role":"model","parts":[{"text":"middle B"}]},
			{"role":"user","parts":[{"text":"next"}]},
			{"role":"model","parts":[{"functionCall":{"name":"list_files","args":{"path":"."}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"list_files","response":{"ok":1}}}]}
		]
	}`)
	if got := after(reqB); bytes.Contains(got, []byte("SECRET MIDDLE A")) || bytes.Contains(got, []byte(secretSig)) {
		t.Fatalf("different middle conversation history must NOT hit byTurn: %s", got)
	}
}

// P0-R01: Even on an exact prefix match, a turn already carrying a proven-local signature
// must NEVER be overwritten by cache!
func TestGeminiExactHitNeverOverwritesProvenLocalSignature(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: auto
rules:
  - auth-indexes: [vtx-1]
    models: ['gemini-4-neon']
`)
	meta := map[string]any{"selected_auth_index": "vtx-1"}
	cachedSig := fakeGeminiSig("cached-exact-sig")
	liveLocalSig := fakeGeminiSig("live-proven-local-sig")

	req1 := pluginapi.RequestInterceptRequest{
		RequestID:    "exact-local-1",
		CallerScope:  "u-local",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     meta,
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"go"}]}]}`),
	}
	after(req1)
	capture("exact-local-1", []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"run","args":{}},"thoughtSignature":"`+cachedSig+`"}]},"finishReason":"STOP"}]}`), false)

	// Register liveLocalSig as proven local on the same (vtx-1, gemini, gemini-4-neon).
	now := time.Now()
	mu.Lock()
	recordSigOwnerLocked([]string{liveLocalSig}, "vtx-1", targetFormatGemini, "gemini-4-neon", now.Add(10*time.Minute), now)
	mu.Unlock()

	req2 := req1
	req2.RequestID = "exact-local-2"
	req2.Body = []byte(`{
		"contents":[
			{"role":"user","parts":[{"text":"go"}]},
			{"role":"model","parts":[{"functionCall":{"name":"run","args":{}},"thoughtSignature":"` + liveLocalSig + `"}]},
			{"role":"user","parts":[{"functionResponse":{"name":"run","response":{"ok":1}}}]}
		]
	}`)
	if got := after(req2); got != nil {
		t.Fatalf("proven-local live signature must NOT be overwritten even on exact prefix match: %s", got)
	}
}

// P1-R01: A cache hit on a model turn MUST STILL scrub any foreign signature attached to
// a structured part or non-restored text part in that same turn!
func TestGeminiCacheHitStillScrubsForeignStructuredSignature(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: auto
rules:
  - auth-indexes: [claude-relay, vtx-1]
    models: ['*']
`)
	goodSig := fakeGeminiSig("vtx-good-fc")
	foreignSig := fakeGeminiSig("claude-foreign-struct")
	now := time.Now()
	mu.Lock()
	recordSigOwnerLocked([]string{foreignSig}, "claude-relay", targetFormatClaude, "gemini-4-neon-cc-any", now.Add(10*time.Minute), now)
	mu.Unlock()

	meta := map[string]any{"selected_auth_index": "vtx-1"}
	req1 := pluginapi.RequestInterceptRequest{
		RequestID:    "struct-1",
		CallerScope:  "u-struct",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     meta,
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"run"}]}]}`),
	}
	after(req1)
	capture("struct-1", []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"inlineData":{"mimeType":"text/plain","data":"YQ=="}},{"functionCall":{"name":"run","args":{}},"thoughtSignature":"`+goodSig+`"}]},"finishReason":"STOP"}]}`), false)

	// Turn 2: exact prefix matches, but inlineData carries a foreign Claude signature!
	req2 := req1
	req2.RequestID = "struct-2"
	req2.Body = []byte(`{
		"contents":[
			{"role":"user","parts":[{"text":"run"}]},
			{"role":"model","parts":[{"inlineData":{"mimeType":"text/plain","data":"YQ=="},"thoughtSignature":"` + foreignSig + `"},{"functionCall":{"name":"run","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"run","response":{"ok":1}}}]}
		]
	}`)
	got := after(req2)
	if len(got) == 0 || !bytes.Contains(got, []byte(goodSig)) || bytes.Contains(got, []byte(foreignSig)) {
		t.Fatalf("cache hit must restore goodSig AND scrub foreign signature on structured part, got %s", got)
	}
}

// P1-R02: If every turn in contents or messages consists solely of foreign empty carriers,
// scrubbing must NEVER fail-open with the original poisoned signatures!
func TestGeminiAllTurnsDroppedNeverReturnsPoisonedBody(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: strict
rules:
  - auth-indexes: [vtx-1, claude-relay]
    models: ['*']
`)
	foreignSig := fakeGeminiSig("all-dropped-foreign")
	now := time.Now()
	mu.Lock()
	recordSigOwnerLocked([]string{foreignSig}, "vtx-1", targetFormatGemini, "gemini-4-neon", now.Add(10*time.Minute), now)
	mu.Unlock()

	// Gemini single-turn foreign-only contents
	rG := pluginapi.RequestInterceptRequest{
		RequestID:    "alldrop-g",
		CallerScope:  "u-ad",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vtx-1"},
		Body:         []byte(`{"contents":[{"role":"model","parts":[{"thought":true,"text":"","thoughtSignature":"` + fakeGeminiSig("unverified-only") + `"}]}]}`),
	}
	gotG := after(rG)
	if len(gotG) == 0 || bytes.Contains(gotG, []byte(fakeGeminiSig("unverified-only"))) {
		t.Fatalf("all-dropped Gemini contents must never fail-open with poisoned sig, got %s", gotG)
	}

	// Claude single-turn foreign-only messages
	rC := pluginapi.RequestInterceptRequest{
		RequestID:    "alldrop-c",
		CallerScope:  "u-ad",
		Model:        "gemini-4-neon-cc-any",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Metadata:     map[string]any{"selected_auth_index": "claude-relay"},
		Body:         []byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"x","signature":"` + foreignSig + `"}]}]}`),
	}
	gotC := after(rC)
	if len(gotC) == 0 || bytes.Contains(gotC, []byte(foreignSig)) {
		t.Fatalf("all-dropped Claude messages must never fail-open with poisoned sig, got %s", gotC)
	}
}

// P1-R04: Non-stream Gemini response without candidate index 0 must be ignored.
func TestGeminiNonStreamWithoutCandidateZeroIgnored(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [vtx-1], models: ['gemini-4-neon']}]")
	sigIdx1 := fakeGeminiSig("nonstream-cand1")
	r := pluginapi.RequestInterceptRequest{
		RequestID:    "nscand-1",
		CallerScope:  "u-nsc",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vtx-1"},
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
	}
	after(r)
	capture("nscand-1", []byte(`{"candidates":[{"index":1,"content":{"role":"model","parts":[{"functionCall":{"name":"f","args":{}},"thoughtSignature":"`+sigIdx1+`"}]},"finishReason":"STOP"}]}`), false)
	mu.Lock()
	_, recorded := sigOwner[sigDigest(sigIdx1)]
	savedCnt := len(saved)
	mu.Unlock()
	if recorded || savedCnt != 0 {
		t.Fatalf("non-stream response without candidate index 0 must be ignored: recorded=%v saved=%d", recorded, savedCnt)
	}
}

// P1-R03: geminiTurnComplete rejects invalid roles and asymmetric single-sided IDs.
func TestGeminiTurnCompleteRejectsInvalidRoleAndMissingIDs(t *testing.T) {
	if isGeminiToolResponseRole("system") || isGeminiToolResponseRole("model") {
		t.Fatal("system/model roles must not pass isGeminiToolResponseRole")
	}
	if !isGeminiToolResponseRole("user") || !isGeminiToolResponseRole("function") || !isGeminiToolResponseRole("") {
		t.Fatal("user/function/empty roles must pass isGeminiToolResponseRole")
	}
	// Calls have IDs, responses omit IDs -> MUST reject!
	callsWithIDs := []any{obj{"functionCall": obj{"id": "c1", "name": "f", "args": obj{}}}}
	respsNoIDs := []any{obj{"functionResponse": obj{"name": "f", "response": obj{}}}}
	if geminiTurnComplete(callsWithIDs, respsNoIDs) {
		t.Fatal("asymmetric IDs (calls have IDs, responses omit IDs) must be rejected")
	}
	// Calls omit IDs, responses have IDs -> MUST reject!
	callsNoIDs := []any{obj{"functionCall": obj{"name": "f", "args": obj{}}}}
	respsWithIDs := []any{obj{"functionResponse": obj{"id": "c1", "name": "f", "response": obj{}}}}
	if geminiTurnComplete(callsNoIDs, respsWithIDs) {
		t.Fatal("asymmetric IDs (calls omit IDs, responses have IDs) must be rejected")
	}
	// Both omit IDs -> allowed!
	if !geminiTurnComplete(callsNoIDs, respsNoIDs) {
		t.Fatal("symmetric no-ID calls/responses should pass")
	}
}

// P1-R05: Signed non-trailing text and signed structured parts are marked lossy (provenance only, no lossy replay cache).
func TestGeminiSignedNonTrailingTextIsLossy(t *testing.T) {
	sig1 := fakeGeminiSig("non-trailing-text")
	_, _, sigs, _, lossy := extractGeminiTurnFromParts([]any{
		obj{"text": "first", "thoughtSignature": sig1},
		obj{"text": "second"},
	})
	if !lossy || len(sigs) != 1 {
		t.Fatalf("signed non-trailing text must be marked lossy while preserving provenance: lossy=%v sigs=%d", lossy, len(sigs))
	}

	sig2 := fakeGeminiSig("structured-part-sig")
	_, _, sigs2, _, lossy2 := extractGeminiTurnFromParts([]any{
		obj{"inlineData": obj{"mimeType": "text/plain", "data": "YQ=="}, "thoughtSignature": sig2},
		obj{"text": "caption"},
	})
	if !lossy2 || len(sigs2) != 1 {
		t.Fatalf("signed structured part must be marked lossy while preserving provenance: lossy=%v sigs=%d", lossy2, len(sigs2))
	}
}

// P1-R06: Frame containing a large structured part + short text parts respects tight streaming budget.
func TestGeminiStreamUnevenPartSizesRespectBudget(t *testing.T) {
	bigVal := strings.Repeat("x", 2048)
	frame := []byte(`{"candidates":[{"index":0,"content":{"parts":[{"text":"a"},{"text":"b"},{"text":"c"},{"functionCall":{"name":"big","args":{"blob":"` + bigVal + `"}}}]}}]}`)
	p := &geminiStreamParser{}
	// Tight budget smaller than raw frame: rejected BEFORE JSON decode!
	_, _, exceeded := p.feed(frame, 1024, 4096)
	if !exceeded {
		t.Fatal("frame exceeding available budget must be rejected before decoding")
	}
	// Budget slightly larger than frame but smaller than frame + overhead: still caught accurately!
	p2 := &geminiStreamParser{}
	_, _, exceeded2 := p2.feed(frame, len(frame)+64, 8192)
	if !exceeded2 {
		t.Fatal("uneven frame with large functionCall must charge full frame size and trip tight budget")
	}
}

// P1-R07: Policy reload during NormalizeRequest still scrubs foreign signatures under latest policy.
func TestPolicyReloadDuringNormalizeStillScrubs(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: auto
rules:
  - auth-indexes: [claude-relay, vertex-prod]
    models: ['*']
`)
	foreignSig := fakeGeminiSig("reload-race-foreign")
	req := pluginapi.RequestInterceptRequest{
		RequestID:    "reload-norm-1",
		CallerScope:  "u-rn",
		Model:        "gemini-4-neon",
		SourceFormat: "claude",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vertex-prod"},
		Body:         []byte(`{"tools":[{"name":"search","description":"d","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"go"}]}`),
	}
	tagged := after(req)
	var src struct {
		Tools []obj `json:"tools"`
	}
	_ = json.Unmarshal(tagged, &src)
	descJSON, _ := json.Marshal(src.Tools[0]["description"])

	// Hot-reconfigure cross-protocol-fallback to strict right before NormalizeRequest runs!
	var newCfg config
	newRules, err := newCfg.parseRules([]byte("cross-protocol-fallback: strict\nrules: [{auth-indexes: [claude-relay, vertex-prod], models: ['*']}]\n"))
	if err != nil {
		t.Fatalf("parseRules: %v", err)
	}
	reconfigure(newRules, newCfg)

	translated := []byte(`{
		"tools":[{"functionDeclarations":[{"name":"search","description":` + string(descJSON) + `}]}],
		"contents":[
			{"role":"user","parts":[{"text":"go"}]},
			{"role":"model","parts":[{"functionCall":{"name":"search","args":{}},"thoughtSignature":"` + foreignSig + `"}]},
			{"role":"user","parts":[{"functionResponse":{"name":"search","response":{"ok":1}}}]}
		]
	}`)
	got := normalize(pluginapi.RequestTransformRequest{FromFormat: "claude", ToFormat: "gemini", Model: "gemini-4-neon", Body: translated})
	if bytes.Contains(got, []byte("[rsc:")) || bytes.Contains(got, []byte(foreignSig)) || !bytes.Contains(got, []byte(geminiBypassSentinel)) {
		t.Fatalf("normalize after hot policy switch to strict must still strip ticket and scrub foreignSig: %s", got)
	}
}

// P1-R02: When a restored cached payload pushes the marshaled request over maxRequestBytes,
// marshalGeminiWithScrubFallback must retain the pure-scrubbed version instead of returning nil!
func TestGeminiRestoreOversizeRetainsScrubbedBody(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: strict
rules:
  - auth-indexes: [vtx-1]
    models: ['gemini-4-neon']
`)
	foreignSig := fakeGeminiSig("oversize-foreign-sig")
	rawOrig := []byte(`{
		"contents":[
			{"role":"user","parts":[{"text":"go"}]},
			{"role":"model","parts":[{"functionCall":{"name":"run","args":{}},"thoughtSignature":"` + foreignSig + `"}]},
			{"role":"user","parts":[{"functionResponse":{"name":"run","response":{"ok":1}}}]}
		]
	}`)
	var body obj
	if !decode(rawOrig, &body) {
		t.Fatal("decode failed")
	}
	contents := body["contents"].([]any)

	// Craft a huge savedTurn (> maxRequestBytes) alongside a valid scrubbed patch.
	hugeSaved, _ := json.Marshal(geminiSavedTurn{
		LeadingThoughts: []obj{{"thought": true, "text": strings.Repeat("Z", maxRequestBytes+1024)}},
		FirstFuncSig:    fakeGeminiSig("huge-valid-sig"),
	})
	mu.Lock()
	fbParts, changed, drop := buildGeminiFallbackPartsLocked(contents[1].(obj)["parts"].([]any), "vtx-1", "gemini-4-neon", fallbackModeStrict, time.Now())
	mu.Unlock()
	if !changed || drop {
		t.Fatalf("expected fallback scrub parts: changed=%v drop=%v", changed, drop)
	}
	patches := []geminiTurnPatch{{
		msgIdx:      1,
		restored:    hugeSaved,
		scrubbed:    fbParts,
		scrubDrop:   false,
		scrubActive: true,
	}}
	out, didRestore, didFallback := marshalGeminiWithScrubFallback(rawOrig, body, contents, patches)
	if out == nil || didRestore || !didFallback {
		t.Fatalf("oversize restore must fall back to pure-scrubbed body: outLen=%d restored=%v fallback=%v", len(out), didRestore, didFallback)
	}
	if bytes.Contains(out, []byte(foreignSig)) || !bytes.Contains(out, []byte(geminiBypassSentinel)) {
		t.Fatalf("pure-scrubbed fallback must scrub foreignSig and inject bypass sentinel: %s", out)
	}
}

// P1-F01: Pure scrub itself pushing a valid <=maxRequestBytes request over maxRequestBytes must NEVER fail-open!
func TestGeminiPureScrubOversizeNeverFailsOpen(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: strict
rules:
  - auth-indexes: [vtx-1]
    models: ['gemini-4-neon']
`)
	// 16-byte valid base64 foreign sig (shorter than 32-byte bypass sentinel) so replacing it
	// pushes a boundary-sized request strictly over maxRequestBytes!
	shortForeign := "AQIDBAUGBwgJCgsM"
	if len(shortForeign) >= len(geminiBypassSentinel) {
		t.Fatalf("fixture requires len(shortForeign) < len(sentinel): %d >= %d", len(shortForeign), len(geminiBypassSentinel))
	}
	prefixJSON := `{"contents":[{"role":"user","parts":[{"text":"`
	suffixJSON := `"}]},{"role":"model","parts":[{"thought":true,"text":"removable-thought-text"},{"functionCall":{"name":"run","args":{}},"thoughtSignature":"` + shortForeign + `"}]},{"role":"user","parts":[{"functionResponse":{"name":"run","response":{"ok":1}}}]}]}`
	padLen := maxRequestBytes - len(prefixJSON) - len(suffixJSON) - 2
	rawOrig := []byte(prefixJSON + strings.Repeat("a", padLen) + suffixJSON)
	if len(rawOrig) > maxRequestBytes {
		t.Fatalf("invalid fixture: raw request exceeds budget: %d > %d", len(rawOrig), maxRequestBytes)
	}
	var body obj
	if !decode(rawOrig, &body) {
		t.Fatal("decode failed")
	}
	contents := body["contents"].([]any)
	mu.Lock()
	fbParts, changed, drop := buildGeminiFallbackPartsLocked(contents[1].(obj)["parts"].([]any), "vtx-1", "gemini-4-neon", fallbackModeStrict, time.Now())
	mu.Unlock()
	if !changed || drop {
		t.Fatalf("expected scrub parts: changed=%v drop=%v", changed, drop)
	}
	patches := []geminiTurnPatch{{msgIdx: 1, scrubbed: fbParts, scrubActive: true}}

	// Explicitly verify precondition on an independent clone: pure scrub MUST exceed maxRequestBytes!
	var probe obj
	if !decode(rawOrig, &probe) {
		t.Fatal("probe decode failed")
	}
	probeRestored, probeFallback := applyGeminiPatches(probe, probe["contents"].([]any), patches, false)
	if probeRestored || !probeFallback {
		t.Fatalf("probe expected pure scrub: restored=%v fallback=%v", probeRestored, probeFallback)
	}
	probeBytes, err := marshalJSONCompact(probe)
	if err != nil {
		t.Fatalf("probe marshal: %v", err)
	}
	if len(probeBytes) <= maxRequestBytes {
		t.Fatalf("fixture does not exercise oversized pure scrub: %d <= %d", len(probeBytes), maxRequestBytes)
	}

	out, didRestore, didFallback := marshalGeminiWithScrubFallback(rawOrig, body, contents, patches)
	if out == nil || didRestore || !didFallback {
		t.Fatalf("pure-scrub near maxRequestBytes must NEVER fail open: outNil=%v restored=%v fallback=%v", out == nil, didRestore, didFallback)
	}
	if bytes.Contains(out, []byte(shortForeign)) || !bytes.Contains(out, []byte(geminiBypassSentinel)) {
		t.Fatalf("pure-scrub output must scrub foreign sig and carry bypass sentinel")
	}
	// Stripping unsigned thought text should also shrink the payload back within maxRequestBytes.
	if len(out) > maxRequestBytes {
		t.Fatalf("expected thought stripping to shrink payload within budget, got %d > %d", len(out), maxRequestBytes)
	}
}

// P1-F01: When a valid <=maxRequestBytes request has BOTH restore AND pure scrub exceed
// maxRequestBytes (with no strippable thoughts), marshalGeminiWithScrubFallback still
// returns the safely scrubbed body instead of failing open!
func TestGeminiRestoreAndPureScrubBothOversize(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: strict
rules:
  - auth-indexes: [vtx-1]
    models: ['gemini-4-neon']
`)
	shortForeign := "AQIDBAUGBwgJCgsM"
	if len(shortForeign) >= len(geminiBypassSentinel) {
		t.Fatalf("fixture requires len(shortForeign) < len(sentinel)")
	}
	prefixJSON := `{"contents":[{"role":"user","parts":[{"text":"`
	suffixJSON := `"}]},{"role":"model","parts":[{"functionCall":{"name":"run","args":{}},"thoughtSignature":"` + shortForeign + `"}]},{"role":"user","parts":[{"functionResponse":{"name":"run","response":{"ok":1}}}]}]}`
	padLen := maxRequestBytes - len(prefixJSON) - len(suffixJSON) - 2
	rawOrig := []byte(prefixJSON + strings.Repeat("b", padLen) + suffixJSON)
	if len(rawOrig) > maxRequestBytes {
		t.Fatalf("invalid fixture: raw request exceeds budget: %d > %d", len(rawOrig), maxRequestBytes)
	}
	var body obj
	if !decode(rawOrig, &body) {
		t.Fatal("decode failed")
	}
	contents := body["contents"].([]any)
	hugeSaved, _ := json.Marshal(geminiSavedTurn{
		LeadingThoughts: []obj{{"thought": true, "text": strings.Repeat("Z", 1024)}},
		FirstFuncSig:    fakeGeminiSig("huge-sig"),
		HasFunctionCall: true,
	})
	mu.Lock()
	fbParts, changed, drop := buildGeminiFallbackPartsLocked(contents[1].(obj)["parts"].([]any), "vtx-1", "gemini-4-neon", fallbackModeStrict, time.Now())
	mu.Unlock()
	if !changed || drop {
		t.Fatalf("expected scrub parts: changed=%v drop=%v", changed, drop)
	}
	patches := []geminiTurnPatch{{msgIdx: 1, restored: hugeSaved, scrubbed: fbParts, scrubActive: true}}

	// Probe 1: verify allowRestore=true succeeds and exceeds maxRequestBytes.
	var probeRestore obj
	if !decode(rawOrig, &probeRestore) {
		t.Fatal("probeRestore decode failed")
	}
	prRestored, _ := applyGeminiPatches(probeRestore, probeRestore["contents"].([]any), patches, true)
	prBytes, err := marshalJSONCompact(probeRestore)
	if err != nil || !prRestored || len(prBytes) <= maxRequestBytes {
		t.Fatalf("fixture must exercise oversized restore: err=%v restored=%v len=%d", err, prRestored, len(prBytes))
	}

	// Probe 2: verify pure scrub also exceeds maxRequestBytes (no strippable thoughts).
	var probeScrub obj
	if !decode(rawOrig, &probeScrub) {
		t.Fatal("probeScrub decode failed")
	}
	psRestored, psFallback := applyGeminiPatches(probeScrub, probeScrub["contents"].([]any), patches, false)
	psBytes, err := marshalJSONCompact(probeScrub)
	if err != nil || psRestored || !psFallback || len(psBytes) <= maxRequestBytes {
		t.Fatalf("fixture must exercise oversized pure scrub: err=%v restored=%v fallback=%v len=%d", err, psRestored, psFallback, len(psBytes))
	}

	out, didRestore, didFallback := marshalGeminiWithScrubFallback(rawOrig, body, contents, patches)
	if out == nil || didRestore || !didFallback {
		t.Fatalf("both-oversize must still return scrubbed fallback instead of failing open: outNil=%v restored=%v fallback=%v", out == nil, didRestore, didFallback)
	}
	if len(out) <= maxRequestBytes {
		t.Fatalf("expected final protective oversized scrubbed output (> %d), got %d", maxRequestBytes, len(out))
	}
	if bytes.Contains(out, []byte(shortForeign)) || !bytes.Contains(out, []byte(geminiBypassSentinel)) {
		t.Fatalf("returned body must be scrubbed and carry bypass sentinel")
	}
}

// P1-F02: Cached [FC(a, signed), FC(b)] replayed against [FC(a), text(" "), FC(b)] must
// detect the split call groups on replay and fall back to pure scrubbing (BOTH groups get sentinel)!
func TestGeminiReplayWhitespaceSeparatedCallGroupsFallbackOnly(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: auto
rules:
  - auth-indexes: [vtx-1]
    models: ['gemini-4-neon']
`)
	meta := map[string]any{"selected_auth_index": "vtx-1"}
	goodSig := fakeGeminiSig("contiguous-group-sig")

	// Capture contiguous single call group [FC(a), FC(b)]
	r1 := pluginapi.RequestInterceptRequest{
		RequestID:    "ws-grp-1",
		CallerScope:  "u-wsgrp",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     meta,
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"run two"}]}]}`),
	}
	after(r1)
	capture("ws-grp-1", []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"a","args":{}},"thoughtSignature":"`+goodSig+`"},{"functionCall":{"name":"b","args":{}}}]},"finishReason":"STOP"}]}`), false)

	// Replay with whitespace text splitting FC(a) and FC(b) into TWO distinct call groups!
	r2 := r1
	r2.RequestID = "ws-grp-2"
	r2.Body = []byte(`{
		"contents":[
			{"role":"user","parts":[{"text":"run two"}]},
			{"role":"model","parts":[
				{"functionCall":{"name":"a","args":{}}},
				{"text":" "},
				{"functionCall":{"name":"b","args":{}}}
			]},
			{"role":"user","parts":[
				{"functionResponse":{"name":"a","response":{"ok":1}}},
				{"functionResponse":{"name":"b","response":{"ok":2}}}
			]}
		]
	}`)
	got := after(r2)
	if len(got) == 0 {
		t.Fatal("expected fallback scrubbing on split call groups")
	}
	var dec struct {
		Contents []struct {
			Parts []obj `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(got, &dec); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	parts := dec.Contents[1].Parts
	if len(parts) != 3 {
		t.Fatalf("expected 3 parts preserved, got %d: %s", len(parts), got)
	}
	if parts[0]["thoughtSignature"] != geminiBypassSentinel || parts[2]["thoughtSignature"] != geminiBypassSentinel {
		t.Fatalf("BOTH whitespace-separated call groups must keep bypass sentinel (no destructive restore): %s", got)
	}
}

// P1-F03: Explicit foreign provider prefixes, CPA carriers, and commentary markers must never be cached.
func TestGeminiCaptureRejectsExplicitForeignReplaySignatures(t *testing.T) {
	badSigs := []string{
		"claude#" + fakeGeminiSig("claude-pfx"),
		cpaGeminiCarrierPfx + fakeGeminiSig("carrier"),
		cpaCommentaryMarker,
		geminiBypassSentinel,
		"not-base64!!!",
	}
	for _, bad := range badSigs {
		if isAdmissibleGeminiReplaySig(bad) {
			t.Fatalf("signature %q must not be admissible for Gemini replay cache", bad)
		}
		savedTurn, _, obs, _, lossy := extractGeminiTurnFromParts([]any{
			obj{"functionCall": obj{"name": "f", "args": obj{}}, "thoughtSignature": bad},
		})
		if !lossy || savedTurn.FirstFuncSig != "" || len(obs) != 0 {
			t.Fatalf("inadmissible sig %q must mark lossy and stay out of FirstFuncSig/observedSigs: lossy=%v first=%q obs=%d", bad, lossy, savedTurn.FirstFuncSig, len(obs))
		}
	}
}

// P1-F03: Leading thought carrying bypass sentinel must NEVER be cached into replay store.
func TestGeminiLeadingThoughtSentinelNeverCached(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [vtx-1], models: ['gemini-4-neon']}]")
	r := pluginapi.RequestInterceptRequest{
		RequestID:    "lead-sent-1",
		CallerScope:  "u-ls",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vtx-1"},
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
	}
	after(r)
	capture("lead-sent-1", []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"thought":true,"text":"plan","thoughtSignature":"skip_thought_signature_validator"},{"functionCall":{"name":"f","args":{}},"thoughtSignature":"`+fakeGeminiSig("ok-fc")+`"}]},"finishReason":"STOP"}]}`), false)
	mu.Lock()
	savedCnt := len(saved)
	mu.Unlock()
	if savedCnt != 0 {
		t.Fatalf("leading thought with bypass sentinel must mark response lossy and not cache replay payload, saved=%d", savedCnt)
	}
}

// P1-R07 / P2-F04: Deterministic test triggering policyGen change RIGHT BETWEEN normalize()'s two mu.Lock() calls!
func TestPolicyGenerationChangesBetweenNormalizeLocks(t *testing.T) {
	configureTest(t, `
cross-protocol-fallback: auto
rules:
  - auth-indexes: [claude-relay, vertex-prod]
    models: ['*']
`)
	foreignSig := fakeGeminiSig("mid-normalize-foreign")
	req := pluginapi.RequestInterceptRequest{
		RequestID:    "mid-norm-1",
		CallerScope:  "u-mn",
		Model:        "gemini-4-neon",
		SourceFormat: "claude",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vertex-prod"},
		Body:         []byte(`{"tools":[{"name":"search","description":"d","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"go"}]}`),
	}
	tagged := after(req)
	var src struct {
		Tools []obj `json:"tools"`
	}
	_ = json.Unmarshal(tagged, &src)
	descJSON, _ := json.Marshal(src.Tools[0]["description"])

	// Inject deterministic policy reload between normalize()'s lock 1 and lock 2!
	fired := false
	testHookAfterNormalizePlan = func() {
		if fired {
			return
		}
		fired = true
		var newCfg config
		newRules, _ := newCfg.parseRules([]byte("cross-protocol-fallback: strict\nrules: [{auth-indexes: [claude-relay, vertex-prod], models: ['*']}]\n"))
		reconfigure(newRules, newCfg)
	}
	t.Cleanup(func() { testHookAfterNormalizePlan = nil })

	translated := []byte(`{
		"tools":[{"functionDeclarations":[{"name":"search","description":` + string(descJSON) + `}]}],
		"contents":[
			{"role":"user","parts":[{"text":"go"}]},
			{"role":"model","parts":[{"functionCall":{"name":"search","args":{}},"thoughtSignature":"` + foreignSig + `"}]},
			{"role":"user","parts":[{"functionResponse":{"name":"search","response":{"ok":1}}}]}
		]
	}`)
	got := normalize(pluginapi.RequestTransformRequest{FromFormat: "claude", ToFormat: "gemini", Model: "gemini-4-neon", Body: translated})
	if !fired {
		t.Fatal("testHookAfterNormalizePlan was not invoked")
	}
	if bytes.Contains(got, []byte("[rsc:")) || bytes.Contains(got, []byte(foreignSig)) || !bytes.Contains(got, []byte(geminiBypassSentinel)) {
		t.Fatalf("policy reload between normalize() locks must still scrub foreignSig under new strict policy: %s", got)
	}
}

// P2-F01: sigDigests must compact its backing array so len == cap after deduplication.
func TestSigDigestsCompactsBackingArray(t *testing.T) {
	dup := fakeGeminiSig("dup-sig")
	d := sigDigests([]string{dup, dup, dup, dup, geminiBypassSentinel, ""})
	if len(d) != 1 || cap(d) != 1 {
		t.Fatalf("expected compacted sigDigests len=1 cap=1, got len=%d cap=%d", len(d), cap(d))
	}
}

// P2-F02: Non-string role values must be rejected by isGeminiToolResponseRole.
func TestGeminiToolResponseRoleRejectsNonString(t *testing.T) {
	for _, bad := range []any{12345, true, obj{}, []any{}} {
		if isGeminiToolResponseRole(bad) {
			t.Fatalf("non-string role %#v must be rejected", bad)
		}
	}
	for _, good := range []any{nil, "", "user", " USER ", "function"} {
		if !isGeminiToolResponseRole(good) {
			t.Fatalf("valid role %#v should be accepted", good)
		}
	}
}

// P1-F03: Restore must validate EVERY signature in geminiSavedTurn (not just existence of one
// admissible signature) and reject provider-prefixed carrier/commentary markers cleanly.
func TestGeminiReplayRejectsMixedAdmissibleAndInvalidSignatures(t *testing.T) {
	validFC := fakeGeminiSig("valid-fc")
	validLead := fakeGeminiSig("valid-lead")
	foreignFC := "claude#" + fakeGeminiSig("foreign-fc")

	// Also verify provider-prefixed carrier and commentary markers are rejected explicitly.
	for _, wrapped := range []string{
		"gemini#" + cpaCommentaryMarker,
		"vertex#" + cpaGeminiCarrierPfx + fakeGeminiSig("wrapped"),
	} {
		if isAdmissibleGeminiReplaySig(wrapped) {
			t.Fatalf("provider-prefixed invalid marker %q must be rejected", wrapped)
		}
	}

	cases := []struct {
		name        string
		turn        geminiSavedTurn
		wantRestore bool
	}{
		{
			name: "valid_fc_with_sentinel_leading_thought",
			turn: geminiSavedTurn{
				HasFunctionCall: true,
				FirstFuncSig:    validFC,
				LeadingThoughts: []obj{{"thought": true, "text": "plan", "thoughtSignature": geminiBypassSentinel}},
			},
			wantRestore: false,
		},
		{
			name: "foreign_fc_with_valid_leading_thought",
			turn: geminiSavedTurn{
				HasFunctionCall: true,
				FirstFuncSig:    foreignFC,
				LeadingThoughts: []obj{{"thought": true, "text": "plan", "thoughtSignature": validLead}},
			},
			wantRestore: false,
		},
		{
			name: "valid_fc_with_carrier_leading_thought",
			turn: geminiSavedTurn{
				HasFunctionCall: true,
				FirstFuncSig:    validFC,
				LeadingThoughts: []obj{{"thought": true, "text": "plan", "thoughtSignature": cpaGeminiCarrierPfx + validLead}},
			},
			wantRestore: false,
		},
		{
			name: "valid_fc_with_commentary_leading_thought",
			turn: geminiSavedTurn{
				HasFunctionCall: true,
				FirstFuncSig:    validFC,
				LeadingThoughts: []obj{{"thought": true, "text": "plan", "thoughtSignature": cpaCommentaryMarker}},
			},
			wantRestore: false,
		},
		{
			name: "valid_fc_with_non_string_leading_sig",
			turn: geminiSavedTurn{
				HasFunctionCall: true,
				FirstFuncSig:    validFC,
				LeadingThoughts: []obj{{"thought": true, "text": "plan", "thoughtSignature": 12345}},
			},
			wantRestore: false,
		},
		{
			name: "valid_fc_with_unsigned_leading_thought",
			turn: geminiSavedTurn{
				HasFunctionCall: true,
				FirstFuncSig:    validFC,
				LeadingThoughts: []obj{{"thought": true, "text": "plan"}},
			},
			wantRestore: true,
		},
		{
			name: "valid_fc_with_valid_leading_thought",
			turn: geminiSavedTurn{
				HasFunctionCall: true,
				FirstFuncSig:    validFC,
				LeadingThoughts: []obj{{"thought": true, "text": "plan", "thoughtSignature": validLead}},
			},
			wantRestore: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rawTurn, _ := json.Marshal(tc.turn)
			body := obj{
				"contents": []any{
					obj{"role": "user", "parts": []any{obj{"text": "hi"}}},
					obj{"role": "model", "parts": []any{obj{"functionCall": obj{"name": "run", "args": obj{}}}}},
					obj{"role": "user", "parts": []any{obj{"functionResponse": obj{"name": "run", "response": obj{"ok": 1}}}}},
				},
			}
			contents := body["contents"].([]any)
			fbParts := []any{obj{"functionCall": obj{"name": "run", "args": obj{}}, "thoughtSignature": geminiBypassSentinel}}
			patches := []geminiTurnPatch{{
				msgIdx:      1,
				restored:    rawTurn,
				scrubbed:    fbParts,
				scrubActive: true,
			}}
			gotRestore, gotFallback := applyGeminiPatches(body, contents, patches, true)
			if gotRestore != tc.wantRestore {
				t.Fatalf("gotRestore=%v want %v (gotFallback=%v)", gotRestore, tc.wantRestore, gotFallback)
			}
			encoded, _ := marshalJSONCompact(body)
			if !tc.wantRestore {
				if !gotFallback {
					t.Fatal("rejected restore must fall back cleanly to scrubbed parts")
				}
				if !bytes.Contains(encoded, []byte(geminiBypassSentinel)) || bytes.Contains(encoded, []byte(foreignFC)) || bytes.Contains(encoded, []byte(cpaGeminiCarrierPfx)) || bytes.Contains(encoded, []byte(cpaCommentaryMarker)) {
					t.Fatalf("fallback output leaked invalid cached signature: %s", encoded)
				}
			} else if !bytes.Contains(encoded, []byte(validFC)) {
				t.Fatalf("expected valid restore to contain validFC: %s", encoded)
			}
		})
	}
}
