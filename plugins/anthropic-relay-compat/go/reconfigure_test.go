package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func reconfigureTest(t *testing.T, yamlCfg string) {
	t.Helper()
	raw, _ := json.Marshal(lifecycleRequest{SchemaVersion: pluginabi.SchemaVersion, ConfigYAML: []byte(yamlCfg)})
	if _, err := handleMethod(pluginabi.MethodPluginReconfigure, raw); err != nil {
		t.Fatalf("reconfigure failed: %v", err)
	}
}

func TestReconfigureNoopPreservesCacheAndInFlight(t *testing.T) {
	cfg := "rules:\n  - auth-indexes: [abc]\n    models: ['*']\ncache-ttl: 30m\n"
	configureTest(t, cfg)

	// Capture Turn 1 into saved + byTurn.
	r1 := pluginapi.RequestInterceptRequest{
		RequestID: "r1", CallerScope: "c1", Model: "m1",
		SourceFormat: "claude", ToFormat: "claude", Stream: true,
		Metadata: map[string]any{"selected_auth_index": "abc"},
		Body:     []byte(`{"messages":[{"role":"user","content":"turn1"}]}`),
	}
	after(r1)
	for _, ev := range []string{
		`data: {"type":"message_start"}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan1"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}`,
		`data: {"type":"content_block_stop","index":0}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_1","name":"search","input":{"q":"a"}}}`,
		`data: {"type":"content_block_stop","index":1}`,
		`data: {"type":"message_stop"}`,
	} {
		chunk("r1", []byte(ev+"\n\n"))
	}

	// Start in-flight Turn 2 stream and feed partial SSE chunks.
	r2 := r1
	r2.RequestID = "r2"
	r2.Body = []byte(`{"messages":[{"role":"user","content":"turn1"},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"search","input":{"q":"a"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"res1"}]}]}`)
	if got := after(r2); !bytes.Contains(got, []byte(`"signature":"sig-1"`)) {
		t.Fatalf("turn 2 did not restore sig-1: %s", got)
	}
	chunk("r2", []byte("data: {\"type\":\"message_start\"}\n\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"sig-2\"}}\n\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))

	// CPA fires MethodPluginReconfigure with identical config during active stream (e.g. unrelated config.yaml reload).
	reconfigureTest(t, cfg)

	// Finish in-flight Turn 2 stream after reconfigure!
	chunk("r2", []byte("data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"call_2\",\"name\":\"patch\",\"input\":{\"f\":\"x\"}}}\n\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\ndata: {\"type\":\"message_stop\"}\n\n"))

	// Turn 3 must restore BOTH sig-1 (survived reconfigure in saved) AND sig-2 (in-flight capture survived reconfigure)!
	r3 := r1
	r3.RequestID = "r3"
	r3.Body = []byte(`{"messages":[{"role":"user","content":"turn1"},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"search","input":{"q":"a"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"res1"}]},{"role":"assistant","content":[{"type":"tool_use","id":"call_2","name":"patch","input":{"f":"x"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_2","content":"res2"}]}]}`)
	got3 := after(r3)
	if !bytes.Contains(got3, []byte(`"signature":"sig-1"`)) || !bytes.Contains(got3, []byte(`"signature":"sig-2"`)) {
		t.Fatalf("expected both sig-1 and sig-2 restored after noop reconfigure, got: %s", got3)
	}
	mu.Lock()
	noopCount := eventCounts["reconfigure_noop"]
	mu.Unlock()
	if noopCount == 0 {
		t.Fatal("expected reconfigure_noop counter > 0")
	}
}

func TestReconfigureChangedPreservesMatchingAndPrunesRemoved(t *testing.T) {
	configureTest(t, "rules:\n  - auth-indexes: [authA, authB]\n    models: ['*']\n")

	makeReq := func(reqID, auth, toolID, sig string) {
		r := pluginapi.RequestInterceptRequest{
			RequestID: reqID, CallerScope: "u", Model: "m",
			SourceFormat: "claude", ToFormat: "claude",
			Metadata: map[string]any{"selected_auth_index": auth},
			Body:     []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
		}
		after(r)
		capture(reqID, []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"`+sig+`"},{"type":"tool_use","id":"`+toolID+`","name":"f","input":{}}]}`), false)
	}

	makeReq("a1", "authA", "callA", "sig-A")
	makeReq("b1", "authB", "callB", "sig-B")

	// Start in-flight captures for both authA and authB.
	for _, pair := range [][2]string{{"a-live", "authA"}, {"b-live", "authB"}} {
		after(pluginapi.RequestInterceptRequest{
			RequestID: pair[0], CallerScope: "u", Model: "m",
			SourceFormat: "claude", ToFormat: "claude", Stream: true,
			Metadata: map[string]any{"selected_auth_index": pair[1]},
			Body:     []byte(`{"messages":[{"role":"user","content":"live"}]}`),
		})
	}

	// Reconfigure: keep authA, remove authB, add authC, toggle diagnostics + raise TTL.
	reconfigureTest(t, "diagnostics: true\ncache-ttl: 1h\nrules:\n  - auth-indexes: [authA, authC]\n    models: ['*']\n")

	mu.Lock()
	_, aLive := active["a-live"]
	_, bLive := active["b-live"]
	mu.Unlock()
	if !aLive || bLive {
		t.Fatalf("want a-live=true b-live=false after rule prune, got %v %v", aLive, bLive)
	}

	// authA cached signature survives!
	followA := pluginapi.RequestInterceptRequest{
		RequestID: "a2", CallerScope: "u", Model: "m",
		SourceFormat: "claude", ToFormat: "claude",
		Metadata: map[string]any{"selected_auth_index": "authA"},
		Body:     []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"callA","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"callA","content":"ok"}]}]}`),
	}
	if got := after(followA); !bytes.Contains(got, []byte(`"signature":"sig-A"`)) {
		t.Fatalf("expected authA signature preserved across reconfigure, got: %s", got)
	}

	// Even if authB is immediately re-added, its purged cache entry must NOT come back!
	reconfigureTest(t, "rules:\n  - auth-indexes: [authA, authB]\n    models: ['*']\n")
	followB := followA
	followB.RequestID = "b2"
	followB.Metadata = map[string]any{"selected_auth_index": "authB"}
	followB.Body = []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"callB","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"callB","content":"ok"}]}]}`)
	if got := after(followB); len(got) != 0 {
		t.Fatalf("removed authB signature must have been purged, got: %s", got)
	}

	// Deterministic remove+re-add finalize race:
	// Capture authB and authA out of consumeLocked, then remove authB and immediately re-add authB
	// BEFORE finalizeCapture runs. Stale authB finalizer MUST be rejected while unaffected authA succeeds.
	rawB := []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"sig-B-stale"},{"type":"tool_use","id":"callB_race","name":"f","input":{}}]}`)
	rawA := []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"sig-A-ok"},{"type":"tool_use","id":"callA_race","name":"f","input":{}}]}`)
	mu.Lock()
	cGen, rGen := cacheGen, ruleGen
	mu.Unlock()
	reconfigureTest(t, "rules:\n  - auth-indexes: [authA]\n    models: ['*']\n")
	reconfigureTest(t, "rules:\n  - auth-indexes: [authA, authB]\n    models: ['*']\n")
	scopeB := hash([]any{"authB", "m", "u", "claude", nil})
	scopeA := hash([]any{"authA", "m", "u", "claude", nil})
	finalizeCapture("race-B", "authB", "m", hash("u"), scopeB, hash("prefixB"), nil, rawB, false, cGen, rGen, time.Minute)
	finalizeCapture("race-A", "authA", "m", hash("u"), scopeA, hash("prefixA"), nil, rawA, false, cGen, rGen, time.Minute)
	mu.Lock()
	var foundB, foundA bool
	for _, v := range saved {
		if v.authID == "authB" && bytes.Contains(v.signed, []byte("sig-B-stale")) {
			foundB = true
		}
		if v.authID == "authA" && bytes.Contains(v.signed, []byte("sig-A-ok")) {
			foundA = true
		}
	}
	mu.Unlock()
	if foundB || !foundA {
		t.Fatalf("want stale removed authB rejected (false) and unaffected authA accepted (true), got foundB=%v foundA=%v", foundB, foundA)
	}
}

func TestReconfigureShrinksTTLWithoutShorteningTombstones(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		configureTest(t, "cache-ttl: 10m\nrules: [{auth-indexes: [abc], models: ['*']}]")
		r := pluginapi.RequestInterceptRequest{
			RequestID: "ttl-1", CallerScope: "u", Model: "m",
			SourceFormat: "claude", ToFormat: "claude",
			Metadata: map[string]any{"selected_auth_index": "abc"},
			Body:     []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
		}
		after(r)
		capture("ttl-1", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"sig-ttl"},{"type":"tool_use","id":"call_ttl","name":"f","input":{}}]}`), false)

		// Install a 10m ambiguity tombstone alongside the live entry.
		ambKey := hash("amb-tombstone")
		mu.Lock()
		setByTurnLocked(ambKey, turnSlot{callerKey: hash("u"), ambiguous: true, expires: time.Now().Add(10 * time.Minute)}, time.Now())
		mu.Unlock()

		// Shrink TTL to 10s via reconfigure.
		reconfigureTest(t, "cache-ttl: 10s\nrules: [{auth-indexes: [abc], models: ['*']}]")

		time.Sleep(11 * time.Second)
		follow := r
		follow.RequestID = "ttl-2"
		follow.Body = []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"call_ttl","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_ttl","content":"ok"}]}]}`)
		if got := after(follow); len(got) != 0 {
			t.Fatalf("expected live entry expired after TTL shrink, got: %s", got)
		}
		mu.Lock()
		slot, stillHasAmb := byTurn[ambKey]
		mu.Unlock()
		if !stillHasAmb || !slot.ambiguous {
			t.Fatal("TTL shrink must not prematurely shorten unexpired ambiguity tombstone")
		}
	})
}
