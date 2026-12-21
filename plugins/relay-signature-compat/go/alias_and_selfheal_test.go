package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestAliasBidirectionalRuleAndSharedCacheReplay(t *testing.T) {
	// Case 1: Rule configured on ALIAS ("gemini-4-neon-cc-any");
	// Turn 1 uses alias -> Turn 2 calls canonical upstream ("gemini-4-neon-cc-format") directly -> hits same cache!
	configureTest(t, `rules:
 - auth-indexes: [relay-1]
   models: [gemini-4-neon-cc-any]`)

	req1 := pluginapi.RequestInterceptRequest{
		RequestID:      "alias-t1",
		CallerScope:    "hermes-jun",
		Model:          "gemini-4-neon-cc-format",
		RequestedModel: "gemini-4-neon-cc-any",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "relay-1"},
		Body:           []byte(`{"messages":[{"role":"user","content":"check status"}]}`),
	}
	if out := after(req1); len(out) != 0 {
		t.Fatalf("unexpected turn 1 rewrite: %s", out)
	}
	resp1, _ := json.Marshal(pluginapi.ResponseInterceptRequest{
		RequestID:  "alias-t1",
		Kind:       "execution",
		StatusCode: 200,
		Body:       []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"plan","signature":"sig-alias-shared-1"},{"type":"tool_use","id":"call_1","name":"lookup","input":{"k":1}}]}`),
	})
	if _, err := handleMethod(pluginabi.MethodResponseInterceptAfter, resp1); err != nil {
		t.Fatalf("capture turn 1 failed: %v", err)
	}

	// Turn 2: call canonical upstream model directly (no alias) -> MUST match via learned alias & hit cache!
	req2 := pluginapi.RequestInterceptRequest{
		RequestID:      "alias-t2-canonical",
		CallerScope:    "hermes-jun",
		Model:          "gemini-4-neon-cc-format",
		RequestedModel: "gemini-4-neon-cc-format",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "relay-1"},
		Body:           []byte(`{"messages":[{"role":"user","content":"check status"},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"lookup","input":{"k":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok"}]}]}`),
	}
	out2 := after(req2)
	if !bytes.Contains(out2, []byte(`"signature":"sig-alias-shared-1"`)) {
		t.Fatalf("expected canonical model turn to hit alias-captured cache, got: %s", out2)
	}

	// Reconfigure with same alias rule must preserve cache; removing it must prune cache.
	reconfigureTest(t, `rules:
 - auth-indexes: [relay-1]
   models: [gemini-4-neon-cc-any]`)
	mu.Lock()
	keptSaved := len(saved)
	mu.Unlock()
	if keptSaved == 0 {
		t.Fatal("expected alias-admitted cache entry to survive reconfigure")
	}

	// Case 2: Rule configured on CANONICAL upstream ("gemini-4-neon-cc-format");
	// Turn 1 uses canonical -> Turn 2 uses alias -> hits same cache!
	configureTest(t, `rules:
 - auth-indexes: [relay-1]
   models: [gemini-4-neon-cc-format]`)

	req3 := pluginapi.RequestInterceptRequest{
		RequestID:      "canon-t1",
		CallerScope:    "hermes-jun",
		Model:          "gemini-4-neon-cc-format",
		RequestedModel: "gemini-4-neon-cc-format",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "relay-1"},
		Body:           []byte(`{"messages":[{"role":"user","content":"deploy"}]}`),
	}
	_ = after(req3)
	resp3, _ := json.Marshal(pluginapi.ResponseInterceptRequest{
		RequestID:  "canon-t1",
		Kind:       "execution",
		StatusCode: 200,
		Body:       []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"plan2","signature":"sig-canon-shared-2"},{"type":"tool_use","id":"call_2","name":"run","input":{"x":2}}]}`),
	})
	if _, err := handleMethod(pluginabi.MethodResponseInterceptAfter, resp3); err != nil {
		t.Fatalf("capture canon turn 1 failed: %v", err)
	}

	req4 := pluginapi.RequestInterceptRequest{
		RequestID:      "canon-t2-alias",
		CallerScope:    "hermes-jun",
		Model:          "gemini-4-neon-cc-format",
		RequestedModel: "gemini-4-neon-cc-any",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "relay-1"},
		Body:           []byte(`{"messages":[{"role":"user","content":"deploy"},{"role":"assistant","content":[{"type":"tool_use","id":"call_2","name":"run","input":{"x":2}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_2","content":"done"}]}]}`),
	}
	out4 := after(req4)
	if !bytes.Contains(out4, []byte(`"signature":"sig-canon-shared-2"`)) {
		t.Fatalf("expected alias turn to hit canonical-captured cache, got: %s", out4)
	}

	// Unmapped model with alias name as upstream model must NOT falsely match canonical-only rule.
	reqUnmapped := pluginapi.RequestInterceptRequest{
		RequestID:      "unmapped-alias",
		CallerScope:    "hermes-jun",
		Model:          "gemini-4-neon-cc-any",
		RequestedModel: "gemini-4-neon-cc-any",
		SourceFormat:   "claude",
		ToFormat:       "claude",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "relay-1"},
		Body:           []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
	}
	_ = after(reqUnmapped)
	mu.Lock()
	unmappedActive := active["unmapped-alias"]
	mu.Unlock()
	if unmappedActive != nil {
		t.Fatal("unmapped model must not falsely match canonical-only rule")
	}
}

func TestNegativeFeedbackRevocationSelfHealAndPersistence(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "prov-revoke.json")
	cfgYAML := "provenance-persistence: auto\nprovenance-file: " + storePath + "\nprovenance-flush-interval: 10m\nrules:\n - auth-indexes: [newapi-cred]\n   models: [gemini-4-neon]\n"
	configureTest(t, cfgYAML)
	defer shutdownReset()

	// 1. Capture a real Gemini signature under newapi-cred / gemini-4-neon.
	req1 := pluginapi.RequestInterceptRequest{
		RequestID:    "rev-t1",
		CallerScope:  "jun",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Stream:       false,
		Metadata:     map[string]any{"selected_auth_index": "newapi-cred"},
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"run tool"}]}]}`),
	}
	_ = after(req1)
	resp1, _ := json.Marshal(pluginapi.ResponseInterceptRequest{
		RequestID:  "rev-t1",
		Kind:       "execution",
		StatusCode: 200,
		Body:       []byte(`{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"secret-thought"},{"functionCall":{"name":"read","args":{"p":"a"}},"thoughtSignature":"AY89a1-subchannel-A-secret"}]},"finishReason":"STOP"}]}`),
	})
	if _, err := handleMethod(pluginabi.MethodResponseInterceptAfter, resp1); err != nil {
		t.Fatalf("capture failed: %v", err)
	}

	// 2. Next turn carries the previously local signature, and upstream (e.g. New-API switched sub-channel)
	// rejects it with HTTP 400 Invalid thought signature.
	req2Body := []byte(`{"contents":[{"role":"user","parts":[{"text":"run tool"}]},{"role":"model","parts":[{"thought":true,"text":"secret-thought"},{"functionCall":{"name":"read","args":{"p":"a"}},"thoughtSignature":"AY89a1-subchannel-A-secret"}]},{"role":"user","parts":[{"functionResponse":{"name":"read","response":{"ok":true}}}]}]}`)
	req2 := pluginapi.RequestInterceptRequest{
		RequestID:    "rev-t2-fail",
		CallerScope:  "jun",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Stream:       false,
		Metadata:     map[string]any{"selected_auth_index": "newapi-cred"},
		Body:         req2Body,
	}
	// First attempt trusts local provenance -> passes through untouched.
	if out := after(req2); len(out) != 0 {
		t.Fatalf("expected initial local signature to pass through, got: %s", out)
	}

	// Non-revoking error ("missing thought_signature") must NOT revoke valid local signatures.
	completeRawMissing, _ := json.Marshal(pluginapi.RequestCompletion{
		RequestID:  "rev-t2-fail",
		StatusCode: 400,
		Error:      "Function call is missing a thought_signature",
	})
	if _, err := handleMethod(pluginabi.MethodRequestComplete, completeRawMissing); err != nil {
		t.Fatalf("complete missing failed: %v", err)
	}
	mu.Lock()
	clsAfterMissing := classifySigLocked("AY89a1-subchannel-A-secret", "newapi-cred", targetFormatGemini, "gemini-4-neon", time.Now())
	mu.Unlock()
	if clsAfterMissing != sigClassLocal {
		t.Fatalf("missing-signature error must not revoke local sig, got class=%v", clsAfterMissing)
	}

	// Re-issue and simulate genuine 400 Invalid thought signature!
	req2.RequestID = "rev-t2-invalid"
	_ = after(req2)
	completeRawInvalid, _ := json.Marshal(pluginapi.RequestCompletion{
		RequestID:  "rev-t2-invalid",
		StatusCode: 400,
		Error:      "HTTP 400: Invalid thought signature.",
	})
	if _, err := handleMethod(pluginabi.MethodRequestComplete, completeRawInvalid); err != nil {
		t.Fatalf("complete invalid failed: %v", err)
	}

	// 3. Immediate retry on the SAME credential/model MUST scrub the revoked signature and inject bypass sentinel!
	req2Retry := req2
	req2Retry.RequestID = "rev-t2-retry"
	healed := after(req2Retry)
	if len(healed) == 0 {
		t.Fatal("expected retry after 400 revocation to self-heal")
	}
	if bytes.Contains(healed, []byte("AY89a1-subchannel-A-secret")) {
		t.Fatalf("revoked signature was not scrubbed on retry: %s", healed)
	}
	if !bytes.Contains(healed, []byte(geminiBypassSentinel)) {
		t.Fatalf("expected bypass sentinel after scrubbing revoked signature: %s", healed)
	}

	// 4. Persist to disk, verify ZERO plaintext, restart plugin, verify revocation survives restart!
	if _, _, _, err := flushProvenanceSnapshot("manual"); err != nil {
		t.Fatalf("manual flush failed: %v", err)
	}
	rawDisk, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("read snapshot failed: %v", err)
	}
	if bytes.Contains(rawDisk, []byte("AY89a1-subchannel-A-secret")) || bytes.Contains(rawDisk, []byte("secret-thought")) {
		t.Fatalf("cold snapshot leaked plaintext signature or thought: %s", rawDisk)
	}

	// Simulate full process restart.
	shutdownReset()
	configureTest(t, cfgYAML)
	mu.Lock()
	clsAfterRestart := classifySigLocked("AY89a1-subchannel-A-secret", "newapi-cred", targetFormatGemini, "gemini-4-neon", time.Now())
	mu.Unlock()
	if clsAfterRestart != sigClassKnownForeign {
		t.Fatalf("expected revoked signature to remain known-foreign after restart, got %v", clsAfterRestart)
	}
}

func TestToollessOpenAIAndCodexResponsesForeignScrubbing(t *testing.T) {
	configureTest(t, `rules:
 - auth-indexes: [cred-a, cred-b]
   models: [gemini-4-neon]`)

	now := time.Now()
	mu.Lock()
	recordSigOwnerLocked([]string{"sig-from-cred-a"}, "cred-a", targetFormatGemini, "gemini-4-neon", now.Add(time.Hour), now)
	recordSigOwnerLocked([]string{"sig-from-cred-b"}, "cred-b", targetFormatGemini, "gemini-4-neon", now.Add(time.Hour), now)
	mu.Unlock()

	// 1. Tool-less OpenAI Chat Completions targeting cred-b carrying cred-a's foreign signature -> scrubbed!
	oaiBody := []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"read","arguments":"{}"},"extra_content":{"google":{"thought_signature":"sig-from-cred-a"}}}]},{"role":"tool","tool_call_id":"call_1","content":"ok"}]}`)
	oaiOut := after(pluginapi.RequestInterceptRequest{
		RequestID:    "toolless-oai-1",
		CallerScope:  "hermes-default",
		Model:        "gemini-4-neon",
		SourceFormat: "openai",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "cred-b"},
		Body:         oaiBody,
	})
	if len(oaiOut) == 0 || bytes.Contains(oaiOut, []byte("sig-from-cred-a")) {
		t.Fatalf("expected foreign OpenAI extra_content signature to be scrubbed, got: %s", oaiOut)
	}

	// Local signature on OpenAI Chat Completions targeting cred-b -> untouched!
	oaiLocalBody := bytes.ReplaceAll(oaiBody, []byte("sig-from-cred-a"), []byte("sig-from-cred-b"))
	oaiLocalOut := after(pluginapi.RequestInterceptRequest{
		RequestID:    "toolless-oai-2",
		CallerScope:  "hermes-default",
		Model:        "gemini-4-neon",
		SourceFormat: "openai",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "cred-b"},
		Body:         oaiLocalBody,
	})
	if len(oaiLocalOut) != 0 {
		t.Fatalf("expected local OpenAI signature to pass through untouched, got: %s", oaiLocalOut)
	}

	// 2. Tool-less Codex Responses targeting cred-b carrying cred-a's CPA Gemini carrier -> reasoning item dropped!
	foreignCarrier := "cpa-gemini-responses-carrier-v1:next:function:" + base64.StdEncoding.EncodeToString([]byte("sig-from-cred-a"))
	localCarrier := "cpa-gemini-responses-carrier-v1:next:function:" + base64.StdEncoding.EncodeToString([]byte("sig-from-cred-b"))
	codexBody, _ := json.Marshal(obj{
		"input": []any{
			obj{"type": "message", "role": "user", "content": "hi"},
			obj{"type": "reasoning", "encrypted_content": foreignCarrier},
			obj{"type": "function_call", "call_id": "call_1", "name": "read", "arguments": "{}"},
			obj{"type": "function_call_output", "call_id": "call_1", "output": "ok"},
		},
	})
	codexOut := after(pluginapi.RequestInterceptRequest{
		RequestID:    "toolless-codex-1",
		CallerScope:  "hermes-jun",
		Model:        "gemini-4-neon",
		SourceFormat: "codex",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "cred-b"},
		Body:         codexBody,
	})
	if len(codexOut) == 0 || bytes.Contains(codexOut, []byte(foreignCarrier)) {
		t.Fatalf("expected foreign Codex Responses reasoning carrier to be dropped, got: %s", codexOut)
	}

	// Local Codex Responses carrier targeting cred-b -> untouched!
	codexLocalBody := bytes.ReplaceAll(codexBody, []byte(foreignCarrier), []byte(localCarrier))
	codexLocalOut := after(pluginapi.RequestInterceptRequest{
		RequestID:    "toolless-codex-2",
		CallerScope:  "hermes-jun",
		Model:        "gemini-4-neon",
		SourceFormat: "codex",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "cred-b"},
		Body:         codexLocalBody,
	})
	if len(codexLocalOut) != 0 {
		t.Fatalf("expected local Codex Responses carrier to pass through untouched, got: %s", codexLocalOut)
	}
}

func TestCrossDownstreamProtocolExactPrefixSharing(t *testing.T) {
	configureTest(t, `rules:
 - auth-indexes: [relay-1]
   models: [claude-sonnet-4-5]`)

	// Turn 1 captured via direct claude.
	req1 := pluginapi.RequestInterceptRequest{
		RequestID:    "xp-t1",
		CallerScope:  "hermes-shared",
		Model:        "claude-sonnet-4-5",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Stream:       false,
		Metadata:     map[string]any{"selected_auth_index": "relay-1"},
		Body:         []byte(`{"tools":[{"name":"lookup","description":"desc"}],"messages":[{"role":"user","content":"exact question"}]}`),
	}
	_ = after(req1)
	resp1, _ := json.Marshal(pluginapi.ResponseInterceptRequest{
		RequestID:  "xp-t1",
		Kind:       "execution",
		StatusCode: 200,
		Body:       []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"th","signature":"sig-xp-exact"},{"type":"tool_use","id":"call_1","name":"lookup","input":{"k":1}}]}`),
	})
	if _, err := handleMethod(pluginabi.MethodResponseInterceptAfter, resp1); err != nil {
		t.Fatalf("capture failed: %v", err)
	}

	// Turn 2 arrives from a DIFFERENT downstream protocol (openai -> claude) with the EXACT same conversation history -> exact prefix HITS!
	oaiReq := pluginapi.RequestInterceptRequest{
		RequestID:    "xp-t2-openai",
		CallerScope:  "hermes-shared",
		Model:        "claude-sonnet-4-5",
		SourceFormat: "openai",
		ToFormat:     "claude",
		Metadata:     map[string]any{"selected_auth_index": "relay-1"},
		Body:         []byte(`{"tools":[{"type":"function","function":{"name":"lookup","description":"desc"}}],"messages":[{"role":"user","content":"exact question"}]}`),
	}
	oaiSrc := after(oaiReq)
	var parsed struct {
		Tools []struct{ Function struct{ Description string } }
	}
	if err := json.Unmarshal(oaiSrc, &parsed); err != nil || len(parsed.Tools) != 1 {
		t.Fatalf("bad bridged openai req: %v", err)
	}
	descJSON, _ := json.Marshal(parsed.Tools[0].Function.Description)
	oaiNorm := callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
		FromFormat: "openai",
		ToFormat:   "claude",
		Model:      "claude-sonnet-4-5",
		Body:       []byte(`{"tools":[{"name":"lookup","description":` + string(descJSON) + `}],"messages":[{"role":"user","content":"exact question"},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"lookup","input":{"k":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok"}]}]}`),
	})
	if !bytes.Contains(oaiNorm, []byte(`"signature":"sig-xp-exact"`)) {
		t.Fatalf("expected exact-prefix cache hit across downstream protocol switch, got: %s", oaiNorm)
	}
}

func TestProvenanceIdleDebounceFlush(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "prov-debounce.json")
	configureTest(t, "provenance-persistence: auto\nprovenance-file: "+storePath+"\nprovenance-flush-interval: 10s\nrules:\n - auth-indexes: [cred-d]\n   models: [gemini-4-neon]\n")
	defer shutdownReset()

	now := time.Now()
	mu.Lock()
	limit.ProvenanceFlushInterval = 40 * time.Millisecond
	recordSigOwnerLocked([]string{"sig-debounce-1"}, "cred-d", targetFormatGemini, "gemini-4-neon", now.Add(time.Hour), now)
	mu.Unlock()
	provFlushWg.Wait()

	// Write a second entry immediately (within the 40ms throttle window) -> must be armed via trailing timer and flushed without a 3rd write!
	mu.Lock()
	recordSigOwnerLocked([]string{"sig-debounce-2"}, "cred-d", targetFormatGemini, "gemini-4-neon", now.Add(time.Hour), time.Now())
	mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(storePath)
		if err == nil {
			var snap provenanceSnapshot
			if json.Unmarshal(raw, &snap) == nil && len(snap.Entries) == 2 {
				return
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("expected idle trailing debounce timer to flush second provenance entry automatically")
}

func TestRecentRuleMissesStatusAndReset(t *testing.T) {
	configureTest(t, `rules:
 - auth-indexes: [cred-covered]
   models: [gemini-4-neon]`)

	_ = after(pluginapi.RequestInterceptRequest{
		RequestID:      "miss-1",
		CallerScope:    "jun",
		Model:          "gemini-4-hydrogen",
		RequestedModel: "gemini-4-hydrogen-alias",
		SourceFormat:   "codex",
		ToFormat:       "gemini",
		Metadata:       map[string]any{"selected_auth_index": "cred-uncovered"},
		Body:           []byte(`{"input":[]}`),
	})

	resp := callManagement(t, http.MethodGet, "/v0/management/plugins/relay-signature-compat/status")
	var st statusResponse
	if err := json.Unmarshal(resp.Body, &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if len(st.RecentRuleMisses) != 1 {
		t.Fatalf("expected 1 recent rule miss, got %d", len(st.RecentRuleMisses))
	}
	m := st.RecentRuleMisses[0]
	if m.AuthIndex != "cred-uncovered" || m.Model != "gemini-4-hydrogen" || m.RequestedModel != "gemini-4-hydrogen-alias" || m.SourceFormat != "codex" || m.ToFormat != "gemini" || m.Count != 1 {
		t.Fatalf("unexpected recent rule miss payload: %+v", m)
	}
	if strings.Contains(string(resp.Body), "secret") {
		t.Fatal("unexpected leak")
	}

	// Reconfiguring to cover that credential/alias clears the resolved miss.
	reconfigureTest(t, `rules:
 - auth-indexes: [cred-covered]
   models: [gemini-4-neon]
 - auth-indexes: [cred-uncovered]
   models: [gemini-4-hydrogen-alias]`)
	resp2 := callManagement(t, http.MethodGet, "/v0/management/plugins/relay-signature-compat/status")
	var st2 statusResponse
	_ = json.Unmarshal(resp2.Body, &st2)
	if len(st2.RecentRuleMisses) != 0 {
		t.Fatalf("expected resolved rule miss to be cleared after reconfigure, got %+v", st2.RecentRuleMisses)
	}
}

func TestGeminiAliasBidirectionalCacheSharing(t *testing.T) {
	// Rule configured on Gemini alias; Turn 1 via alias, Turn 2 via canonical upstream model -> shares replay cache & provenance!
	configureTest(t, `rules:
 - auth-indexes: [gemini-prod]
   models: [gemini-4-neon-any]`)

	req1 := pluginapi.RequestInterceptRequest{
		RequestID:      "gem-alias-t1",
		CallerScope:    "jun",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon-any",
		SourceFormat:   "gemini",
		ToFormat:       "gemini",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "gemini-prod"},
		Body:           []byte(`{"contents":[{"role":"user","parts":[{"text":"check logs"}]}]}`),
	}
	if out := after(req1); len(out) != 0 {
		t.Fatalf("unexpected turn 1 rewrite: %s", out)
	}
	resp1, _ := json.Marshal(pluginapi.ResponseInterceptRequest{
		RequestID:  "gem-alias-t1",
		Kind:       "execution",
		StatusCode: 200,
		Body:       []byte(`{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"thinking-gem"},{"functionCall":{"name":"read_log","args":{"n":10}},"thoughtSignature":"gem-alias-sig-1"}]},"finishReason":"STOP"}]}`),
	})
	if _, err := handleMethod(pluginabi.MethodResponseInterceptAfter, resp1); err != nil {
		t.Fatalf("gemini capture failed: %v", err)
	}

	// Turn 2 arrives on the canonical upstream model name directly (stripped of signature by client) -> MUST restore gem-alias-sig-1!
	req2 := pluginapi.RequestInterceptRequest{
		RequestID:      "gem-alias-t2-canonical",
		CallerScope:    "jun",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon",
		SourceFormat:   "gemini",
		ToFormat:       "gemini",
		Stream:         false,
		Metadata:       map[string]any{"selected_auth_index": "gemini-prod"},
		Body:           []byte(`{"contents":[{"role":"user","parts":[{"text":"check logs"}]},{"role":"model","parts":[{"functionCall":{"name":"read_log","args":{"n":10}}}]},{"role":"user","parts":[{"functionResponse":{"name":"read_log","response":{"lines":10}}}]}]}`),
	}
	out2 := after(req2)
	if !bytes.Contains(out2, []byte(`"gem-alias-sig-1"`)) {
		t.Fatalf("expected Gemini canonical model turn to restore alias-captured signature, got: %s", out2)
	}
}

func TestAliasLinkHydratedFromColdSnapshotAfterRestart(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "prov-alias.json")
	cfgYAML := "provenance-persistence: auto\nprovenance-file: " + storePath + "\nrules:\n - auth-indexes: [gemini-prod]\n   models: [gemini-4-neon-any]\n"
	configureTest(t, cfgYAML)
	defer shutdownReset()

	req1 := pluginapi.RequestInterceptRequest{
		RequestID:      "hyd-t1",
		CallerScope:    "jun",
		Model:          "gemini-4-neon",
		RequestedModel: "gemini-4-neon-any",
		SourceFormat:   "gemini",
		ToFormat:       "gemini",
		Metadata:       map[string]any{"selected_auth_index": "gemini-prod"},
		Body:           []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
	}
	_ = after(req1)
	resp1, _ := json.Marshal(pluginapi.ResponseInterceptRequest{
		RequestID:  "hyd-t1",
		Kind:       "execution",
		StatusCode: 200,
		Body:       []byte(`{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"t"},{"functionCall":{"name":"ping","args":{}},"thoughtSignature":"sig-hydrated-alias-1"}]},"finishReason":"STOP"}]}`),
	})
	if _, err := handleMethod(pluginabi.MethodResponseInterceptAfter, resp1); err != nil {
		t.Fatalf("capture failed: %v", err)
	}
	if _, _, _, err := flushProvenanceSnapshot("manual"); err != nil {
		t.Fatalf("flush failed: %v", err)
	}

	// Simulate full process restart: first request uses canonical upstream model BEFORE any alias request arrives!
	shutdownReset()
	configureTest(t, cfgYAML)

	mu.Lock()
	matchedAfterRestart := matchesRequestWithAliasesLocked(rules, "gemini-prod", "gemini-4-neon", "gemini-4-neon")
	cls := classifySigLocked("sig-hydrated-alias-1", "gemini-prod", targetFormatGemini, "gemini-4-neon", time.Now())
	mu.Unlock()
	if !matchedAfterRestart {
		t.Fatal("expected alias-only rule to match canonical upstream model immediately after cold-snapshot restart")
	}
	if cls != sigClassLocal {
		t.Fatalf("expected persisted provenance signature to stay local after restart, got %v", cls)
	}
}
