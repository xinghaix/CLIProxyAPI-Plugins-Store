package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestTurnFallbackAfterSystemToolsAndHistoryDrift(t *testing.T) {
	var out bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(prev)

	configureTest(t, "diagnostics: true\nrules: [{auth-indexes: [abc], models: ['*']}]")

	// Turn 1: non-Claude OpenAI Chat request bridged to Claude.
	r1 := pluginapi.RequestInterceptRequest{
		RequestID:    "t1",
		CallerScope:  "sk-client-1",
		ToFormat:     "claude",
		SourceFormat: "openai",
		Model:        "gemini-4-neon-cc-format",
		Stream:       true,
		Metadata:     map[string]any{"selected_auth_index": "abc"},
		Body:         []byte(`{"tools":[{"type":"function","function":{"name":"mcp__edge_hunt__someone_patch","description":"patch tool"}}],"messages":[{"role":"user","content":"initial prompt"}]}`),
	}
	src1 := after(r1)
	if len(src1) == 0 {
		t.Fatal("expected bridged request")
	}
	var p1 struct {
		Tools []struct{ Function struct{ Description string } }
	}
	if err := json.Unmarshal(src1, &p1); err != nil || len(p1.Tools) != 1 {
		t.Fatalf("bad bridged payload: %v", err)
	}
	d1, _ := json.Marshal(p1.Tools[0].Function.Description)
	norm1 := []byte(`{"metadata":{"user_id":"derived-uid-1"},"system":[{"type":"text","text":"sys v1"}],"tools":[{"name":"mcp__edge_hunt__someone_patch","description":` + string(d1) + `}],"messages":[{"role":"user","content":"initial prompt"}]}`)
	_ = callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
		FromFormat: "openai", ToFormat: "claude", Model: r1.Model, Stream: true, Body: norm1,
	})
	for _, line := range []string{
		`data: {"type":"message_start"}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"reasoning"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-position-40"}}`,
		`data: {"type":"content_block_stop","index":0}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_patch_40","name":"mcp__edge_hunt__someone_patch","input":{"file":"a.go"}}}`,
		`data: {"type":"content_block_stop","index":1}`,
		`data: {"type":"message_stop"}`,
	} {
		callPluginJSON(t, pluginabi.MethodResponseNormalizeBefore, pluginapi.ResponseTransformRequest{
			FromFormat: "claude", ToFormat: "openai", Model: r1.Model, Stream: true,
			OriginalRequest: src1, Body: []byte(line),
		})
	}

	const histSuffix = `,{"role":"assistant","content":[{"type":"tool_use","id":"call_patch_40","name":"mcp__edge_hunt__someone_patch","input":{"file":"a.go"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_patch_40","content":"patched"}]}`

	runNext := func(name, claudeBodyTemplate, wantEvent string) {
		t.Helper()
		out.Reset()
		r2 := r1
		r2.RequestID = "next-" + name
		src2 := after(r2)
		var p2 struct {
			Tools []struct{ Function struct{ Description string } }
		}
		if err := json.Unmarshal(src2, &p2); err != nil {
			t.Fatalf("%s: bad bridge: %v", name, err)
		}
		d2, _ := json.Marshal(p2.Tools[0].Function.Description)
		body2 := bytes.ReplaceAll([]byte(claudeBodyTemplate), []byte("__DESC__"), d2)
		res := callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
			FromFormat: "openai", ToFormat: "claude", Model: r1.Model, Stream: true, Body: body2,
		})
		if !bytes.Contains(res, []byte(`"signature":"sig-position-40"`)) {
			t.Fatalf("%s: signature not restored: %s", name, res)
		}
		if !bytes.Contains(out.Bytes(), []byte("event="+wantEvent+"\n")) {
			t.Fatalf("%s: want event=%s, got logs:\n%s", name, wantEvent, out.String())
		}
		// Clean up in-flight attempt so subsequent subcases stay independent.
		mu.Lock()
		deleteActiveLocked(r2.RequestID)
		mu.Unlock()
	}

	// 1. Exact prefix still hits Priority 1 (cache_hit).
	runNext("exact", `{"metadata":{"user_id":"derived-uid-1"},"system":[{"type":"text","text":"sys v1"}],"tools":[{"name":"mcp__edge_hunt__someone_patch","description":__DESC__}],"messages":[{"role":"user","content":"initial prompt"}`+histSuffix+`]}`, "cache_hit")

	// 2. Dynamic system prompt drift -> restored via cache_hit_turn.
	runNext("system-drift", `{"metadata":{"user_id":"derived-uid-1"},"system":[{"type":"text","text":"sys v2 with updated skills"}],"tools":[{"name":"mcp__edge_hunt__someone_patch","description":__DESC__}],"messages":[{"role":"user","content":"initial prompt"}`+histSuffix+`]}`, "cache_hit_turn")

	// 3. Dynamic MCP tool added/reordered -> restored via cache_hit_turn.
	runNext("tools-drift", `{"metadata":{"user_id":"derived-uid-1"},"system":[{"type":"text","text":"sys v1"}],"tools":[{"name":"mcp__extra__new_tool","description":"extra"},{"name":"mcp__edge_hunt__someone_patch","description":__DESC__}],"messages":[{"role":"user","content":"initial prompt"}`+histSuffix+`]}`, "cache_hit_turn")

	// 4. 120K pruning/compaction rewrites message 0 AND causes CPA DeriveClaudeUserID to change metadata.user_id -> restored via cache_hit_turn.
	runNext("compacted-and-uid-drift", `{"metadata":{"user_id":"derived-uid-after-compaction"},"system":[{"type":"text","text":"sys v1"}],"tools":[{"name":"mcp__edge_hunt__someone_patch","description":__DESC__}],"messages":[{"role":"user","content":"[compacted earlier history]"}`+histSuffix+`]}`, "cache_hit_turn")
}

func TestTurnFallbackIsolationAndAmbiguity(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [abc, other], models: [m, other]}]")
	captureTurn := func(reqID, userMsg, sig string) {
		r := pluginapi.RequestInterceptRequest{
			RequestID: reqID, CallerScope: "caller-A", Model: "m",
			SourceFormat: "claude", ToFormat: "claude",
			Metadata: map[string]any{"selected_auth_index": "abc"},
			Body:     []byte(fmt.Sprintf(`{"messages":[{"role":"user","content":%q}]}`, userMsg)),
		}
		after(r)
		resp := fmt.Sprintf(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"th","signature":%q},{"type":"tool_use","id":"call_unique_1","name":"lookup","input":{"k":1}}]}`, sig)
		capture(reqID, []byte(resp), false)
	}

	captureTurn("c1", "first prompt", "sig-A")

	baseFollow := pluginapi.RequestInterceptRequest{
		RequestID: "f", CallerScope: "caller-A", Model: "m",
		SourceFormat: "claude", ToFormat: "claude",
		Metadata: map[string]any{"selected_auth_index": "abc"},
		Body:     []byte(`{"system":"drifted","messages":[{"role":"user","content":"compacted"},{"role":"assistant","content":[{"type":"tool_use","id":"call_unique_1","name":"lookup","input":{"k":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_unique_1","content":"ok"}]}]}`),
	}

	// Isolation boundaries must never be crossed even on fallback.
	for name, mutate := range map[string]func(*pluginapi.RequestInterceptRequest){
		"other-caller": func(x *pluginapi.RequestInterceptRequest) { x.CallerScope = "caller-B" },
		"other-auth": func(x *pluginapi.RequestInterceptRequest) {
			x.Metadata = map[string]any{"selected_auth_index": "other"}
		},
		"other-model":  func(x *pluginapi.RequestInterceptRequest) { x.Model = "other" },
		"other-source": func(x *pluginapi.RequestInterceptRequest) { x.SourceFormat = "openai" },
		"caller-metadata": func(x *pluginapi.RequestInterceptRequest) {
			x.Body = bytes.Replace(x.Body, []byte(`"system"`), []byte(`"metadata":{"user_id":"other"},"system"`), 1)
		},
		"mutated-input": func(x *pluginapi.RequestInterceptRequest) {
			x.Body = bytes.Replace(x.Body, []byte(`"k":1`), []byte(`"k":2`), 1)
		},
		"missing-result": func(x *pluginapi.RequestInterceptRequest) {
			x.Body = bytes.Replace(x.Body, []byte(`"tool_use_id":"call_unique_1"`), []byte(`"tool_use_id":"wrong"`), 1)
		},
	} {
		q := baseFollow
		q.RequestID = "iso-" + name
		mutate(&q)
		if got := after(q); len(got) != 0 {
			t.Fatalf("%s leaked signature on fallback: %s", name, got)
		}
	}

	// Verify real bridged SourceFormat isolation (captured under claude, queried via bridged openai).
	oaiReq := pluginapi.RequestInterceptRequest{
		RequestID: "iso-openai-bridge", CallerScope: "caller-A", Model: "m",
		SourceFormat: "openai", ToFormat: "claude",
		Metadata: map[string]any{"selected_auth_index": "abc"},
		Body:     []byte(`{"tools":[{"type":"function","function":{"name":"lookup","description":"desc"}}],"messages":[{"role":"user","content":"compacted"}]}`),
	}
	oaiSrc := after(oaiReq)
	var oaiParsed struct {
		Tools []struct{ Function struct{ Description string } }
	}
	if err := json.Unmarshal(oaiSrc, &oaiParsed); err != nil || len(oaiParsed.Tools) != 1 {
		t.Fatalf("bad bridged openai req: %v", err)
	}
	oaiDesc, _ := json.Marshal(oaiParsed.Tools[0].Function.Description)
	oaiNorm := callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
		FromFormat: "openai", ToFormat: "claude", Model: "m",
		Body: []byte(`{"tools":[{"name":"lookup","description":` + string(oaiDesc) + `}],"messages":[{"role":"user","content":"compacted"},{"role":"assistant","content":[{"type":"tool_use","id":"call_unique_1","name":"lookup","input":{"k":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_unique_1","content":"ok"}]}]}`),
	})
	if bytes.Contains(oaiNorm, []byte(`"signature"`)) {
		t.Fatalf("cross-SourceFormat leaked signature via bridged fallback: %s", oaiNorm)
	}

	// Same caller/auth/model/source with drifted system/messages DOES restore.
	if got := after(baseFollow); !bytes.Contains(got, []byte(`"signature":"sig-A"`)) {
		t.Fatalf("expected fallback restore, got %s", got)
	}

	// Repeated identical visible turns in one drifted request must NOT amplify or ambiguously reuse fallback.
	qRepeat := baseFollow
	qRepeat.RequestID = "repeat-amplification"
	qRepeat.Body = []byte(`{"system":"drifted","messages":[{"role":"user","content":"compacted"},{"role":"assistant","content":[{"type":"tool_use","id":"call_unique_1","name":"lookup","input":{"k":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_unique_1","content":"ok"}]},{"role":"assistant","content":[{"type":"tool_use","id":"call_unique_1","name":"lookup","input":{"k":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_unique_1","content":"ok"}]}]}`)
	if got := after(qRepeat); len(got) != 0 {
		t.Fatalf("repeated visible turn must not restore via fallback: %s", got)
	}

	// Second distinct prompt producing the exact same visible tool_use creates a turnKey collision:
	// fallback MUST become ambiguous and refuse, while exact prefix matches MUST still work!
	captureTurn("c2", "second prompt", "sig-B")
	qAmb := baseFollow
	qAmb.RequestID = "amb-check"
	if got := after(qAmb); len(got) != 0 {
		t.Fatalf("colliding turnKey must not restore via fallback: %s", got)
	}
	qExact := baseFollow
	qExact.RequestID = "exact-after-amb"
	qExact.Body = []byte(`{"messages":[{"role":"user","content":"second prompt"},{"role":"assistant","content":[{"type":"tool_use","id":"call_unique_1","name":"lookup","input":{"k":1}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_unique_1","content":"ok"}]}]}`)
	if got := after(qExact); !bytes.Contains(got, []byte(`"signature":"sig-B"`)) {
		t.Fatalf("exact prefix should still match sig-B even when fallback is ambiguous: %s", got)
	}
}

func TestCacheMissEmptyAndByTurnCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		prev := log.Writer()
		log.SetOutput(&out)
		defer log.SetOutput(prev)

		configureTest(t, "diagnostics: true\ncache-ttl: 10s\nrules: [{auth-indexes: [abc], models: ['*']}]")

		// Miss when cache is completely empty -> cache_miss_empty.
		r := pluginapi.RequestInterceptRequest{
			RequestID: "e1", CallerScope: "u", Model: "m",
			SourceFormat: "claude", ToFormat: "claude",
			Metadata: map[string]any{"selected_auth_index": "abc"},
			Body:     []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok"}]}]}`),
		}
		after(r)
		if !bytes.Contains(out.Bytes(), []byte("event=cache_miss_empty\n")) {
			t.Fatalf("expected cache_miss_empty, got %s", out.String())
		}

		// Capture one entry, verify byTurn populated, then expire and verify both saved & byTurn swept.
		capture("e1", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"s"},{"type":"tool_use","id":"call_2","name":"f","input":{}}]}`), false)
		mu.Lock()
		if len(saved) != 1 || len(byTurn) != 1 {
			t.Fatalf("want saved=1 byTurn=1, got %d %d", len(saved), len(byTurn))
		}
		mu.Unlock()

		// Verify POST /cache/clear clears both saved and byTurn.
		_ = callManagement(t, http.MethodPost, "/v0/management/plugins/anthropic-relay-compat/cache/clear")
		mu.Lock()
		if len(saved) != 0 || len(byTurn) != 0 {
			t.Fatalf("cache/clear left stale entries: saved=%d byTurn=%d", len(saved), len(byTurn))
		}
		mu.Unlock()

		// Capture again, sleep past TTL, verify expiry cleans byTurn too.
		r.RequestID = "e2"
		after(r)
		capture("e2", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"s"},{"type":"tool_use","id":"call_3","name":"f","input":{}}]}`), false)
		time.Sleep(11 * time.Second)
		r.RequestID = "e3"
		after(r)
		mu.Lock()
		if len(saved) != 0 || len(byTurn) != 0 {
			t.Fatalf("expiry left stale entries: saved=%d byTurn=%d", len(saved), len(byTurn))
		}
		mu.Unlock()
	})
}

func TestByTurnFailsClosedPerScopeUnderAmbiguityPressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		configureTest(t, "cache-ttl: 10s\nrules: [{auth-indexes: [abc], models: ['*']}]")
		noisyCaller := hash("noisy-caller")
		// Fill byTurn past maxByTurnEntries with noisy-caller ambiguity tombstones.
		now := time.Now()
		mu.Lock()
		for i := 0; i <= maxByTurnEntries; i++ {
			k := hash(fmt.Sprintf("amb-%d", i))
			setByTurnLocked(k, turnSlot{callerKey: noisyCaller, ambiguous: true, expires: now.Add(10 * time.Second)}, now)
		}
		if len(byTurn) > maxByTurnEntries {
			t.Fatalf("byTurn exceeded cap: %d > %d", len(byTurn), maxByTurnEntries)
		}
		if !scopeBlockedUntil[noisyCaller].After(now) {
			t.Fatal("expected per-caller scopeBlockedUntil after evicting noisy caller's unexpired ambiguity tombstone")
		}
		mu.Unlock()

		// 1. Noisy caller: exact prefix MUST still work, fallback MUST fail closed.
		rNoisy := pluginapi.RequestInterceptRequest{
			RequestID: "p1", CallerScope: "noisy-caller", Model: "m",
			SourceFormat: "claude", ToFormat: "claude",
			Metadata: map[string]any{"selected_auth_index": "abc"},
			Body:     []byte(`{"messages":[{"role":"user","content":"orig"}]}`),
		}
		after(rNoisy)
		capture("p1", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"sig-noisy"},{"type":"tool_use","id":"call_p1","name":"f","input":{}}]}`), false)

		driftedNoisy := rNoisy
		driftedNoisy.RequestID = "p2-drifted"
		driftedNoisy.Body = []byte(`{"system":"changed","messages":[{"role":"user","content":"compacted"},{"role":"assistant","content":[{"type":"tool_use","id":"call_p1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_p1","content":"ok"}]}]}`)
		if got := after(driftedNoisy); len(got) != 0 {
			t.Fatalf("noisy caller fallback must fail closed while scopeBlockedUntil is active, got %s", got)
		}
		exactNoisy := rNoisy
		exactNoisy.RequestID = "p2-exact"
		exactNoisy.Body = []byte(`{"messages":[{"role":"user","content":"orig"},{"role":"assistant","content":[{"type":"tool_use","id":"call_p1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_p1","content":"ok"}]}]}`)
		if got := after(exactNoisy); !bytes.Contains(got, []byte(`"signature":"sig-noisy"`)) {
			t.Fatalf("exact prefix should still restore under per-scope fallback block, got %s", got)
		}

		// 2. Unrelated healthy caller: MUST NOT be DoS'd — both exact AND drifted fallback still work!
		rHealthy := pluginapi.RequestInterceptRequest{
			RequestID: "h1", CallerScope: "healthy-caller", Model: "m",
			SourceFormat: "claude", ToFormat: "claude",
			Metadata: map[string]any{"selected_auth_index": "abc"},
			Body:     []byte(`{"messages":[{"role":"user","content":"healthy"}]}`),
		}
		after(rHealthy)
		capture("h1", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"sig-healthy"},{"type":"tool_use","id":"call_h1","name":"f","input":{}}]}`), false)
		exactHealthy := rHealthy
		exactHealthy.RequestID = "h2"
		exactHealthy.Body = []byte(`{"messages":[{"role":"user","content":"healthy"},{"role":"assistant","content":[{"type":"tool_use","id":"call_h1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_h1","content":"ok"}]}]}`)
		if got := after(exactHealthy); !bytes.Contains(got, []byte(`"signature":"sig-healthy"`)) {
			t.Fatalf("unrelated caller exact replay blocked by noisy caller churn: %s", got)
		}
		driftedHealthy := rHealthy
		driftedHealthy.RequestID = "h2-drifted"
		driftedHealthy.Body = []byte(`{"system":"drifted","messages":[{"role":"user","content":"compacted"},{"role":"assistant","content":[{"type":"tool_use","id":"call_h1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_h1","content":"ok"}]}]}`)
		if got := after(driftedHealthy); !bytes.Contains(got, []byte(`"signature":"sig-healthy"`)) {
			t.Fatalf("unrelated caller drifted fallback starved by noisy caller churn: %s", got)
		}

		// 3. After the blocked tombstone window expires, noisy caller fallback automatically recovers.
		time.Sleep(11 * time.Second)
		rNoisy.RequestID = "p3"
		after(rNoisy)
		capture("p3", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"sig-after"},{"type":"tool_use","id":"call_p3","name":"f","input":{}}]}`), false)
		drifted2 := rNoisy
		drifted2.RequestID = "p4-drifted"
		drifted2.Body = []byte(`{"system":"changed","messages":[{"role":"user","content":"compacted"},{"role":"assistant","content":[{"type":"tool_use","id":"call_p3","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_p3","content":"ok"}]}]}`)
		if got := after(drifted2); !bytes.Contains(got, []byte(`"signature":"sig-after"`)) {
			t.Fatalf("fallback should recover after blocked window expires, got %s", got)
		}

		// 4. Staggered expiry: live pointer created before block gets a conflicting capture DURING block;
		// once the shorter block expires, the invalidated live pointer MUST NOT be restored.
		configureTest(t, "cache-ttl: 20s\nrules: [{auth-indexes: [abc], models: ['*']}]")
		rStag := rNoisy
		rStag.RequestID = "stag-1"
		rStag.Body = []byte(`{"messages":[{"role":"user","content":"stag-A"}]}`)
		after(rStag)
		capture("stag-1", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"sig-stag-A"},{"type":"tool_use","id":"call_stag","name":"f","input":{}}]}`), false)
		// Block caller for 5s (shorter than 20s TTL), then capture conflicting turn during block.
		mu.Lock()
		blockScopeFallbackLocked(noisyCaller, time.Now().Add(5*time.Second), time.Now())
		mu.Unlock()
		rStag2 := rNoisy
		rStag2.RequestID = "stag-2"
		rStag2.Body = []byte(`{"messages":[{"role":"user","content":"stag-B"}]}`)
		after(rStag2)
		capture("stag-2", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"sig-stag-B"},{"type":"tool_use","id":"call_stag","name":"f","input":{}}]}`), false)
		// Wait past the 5s block while the 20s entries are still live: fallback MUST stay ambiguous!
		time.Sleep(6 * time.Second)
		rStagFollow := rNoisy
		rStagFollow.RequestID = "stag-follow"
		rStagFollow.Body = []byte(`{"system":"drifted","messages":[{"role":"user","content":"compacted"},{"role":"assistant","content":[{"type":"tool_use","id":"call_stag","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_stag","content":"ok"}]}]}`)
		if got := after(rStagFollow); len(got) != 0 {
			t.Fatalf("conflict during scope block leaked stale live pointer after block expiry: %s", got)
		}

		// 5. scopeBlockedUntil overflow (>maxByTurnEntries scopes) preserves fail-closed via globalFallbackBlockedUntil.
		mu.Lock()
		tNow := time.Now()
		for i := 0; i <= maxByTurnEntries; i++ {
			blockScopeFallbackLocked(hash(fmt.Sprintf("scope-%d", i)), tNow.Add(8*time.Second), tNow)
		}
		if !globalFallbackBlockedUntil.After(tNow) {
			t.Fatal("expected globalFallbackBlockedUntil after evicting unexpired scope block")
		}
		mu.Unlock()
	})
}

func TestByTurnConflictPreservedWhenVictimLRUEvicted(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [abc], models: ['*']}]")
	captureOne := func(i int, toolID, sig string) {
		r := pluginapi.RequestInterceptRequest{
			RequestID: fmt.Sprintf("lru-%d", i), CallerScope: "u", Model: "m",
			SourceFormat: "claude", ToFormat: "claude",
			Metadata: map[string]any{"selected_auth_index": "abc"},
			Body:     []byte(fmt.Sprintf(`{"messages":[{"role":"user","content":"conv-%d"}]}`, i)),
		}
		after(r)
		resp := fmt.Sprintf(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":%q},{"type":"tool_use","id":%q,"name":"f","input":{}}]}`, sig, toolID)
		capture(r.RequestID, []byte(resp), false)
	}

	// Entry 0 is the oldest LRU item with toolID "shared_call".
	captureOne(0, "shared_call", "sig-0")
	for i := 1; i < maxSavedEntries; i++ {
		captureOne(i, fmt.Sprintf("uniq_%d", i), fmt.Sprintf("sig-%d", i))
	}
	// Entry 128 triggers LRU eviction of entry 0 with the SAME visible toolID ("shared_call").
	captureOne(128, "shared_call", "sig-128")

	follow0 := pluginapi.RequestInterceptRequest{
		RequestID: "follow-0", CallerScope: "u", Model: "m",
		SourceFormat: "claude", ToFormat: "claude",
		Metadata: map[string]any{"selected_auth_index": "abc"},
		Body:     []byte(`{"messages":[{"role":"user","content":"conv-0"},{"role":"assistant","content":[{"type":"tool_use","id":"shared_call","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"shared_call","content":"ok"}]}]}`),
	}
	if got := after(follow0); len(got) != 0 {
		t.Fatalf("evicted conv-0 restored wrong signature via fallback: %s", got)
	}

	// Sequential case: evict entry 1 ("uniq_1") with an UNRELATED entry 129, THEN later
	// capture entry 130 with a different prefix ("conv-130") reusing "uniq_1".
	captureOne(129, "unrelated_129", "sig-129")
	captureOne(130, "uniq_1", "sig-130")
	follow1 := follow0
	follow1.RequestID = "follow-1"
	follow1.Body = []byte(`{"messages":[{"role":"user","content":"conv-1"},{"role":"assistant","content":[{"type":"tool_use","id":"uniq_1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"uniq_1","content":"ok"}]}]}`)
	if got := after(follow1); len(got) != 0 {
		t.Fatalf("sequentially evicted conv-1 restored wrong signature via fallback: %s", got)
	}

	// Fallback must remain ambiguous even after repeated captures of the same evicted turn.
	captureOne(2, "uniq_2", "sig-2-reborn")
	follow2Drift := follow0
	follow2Drift.RequestID = "follow-2-drift"
	follow2Drift.Body = []byte(`{"system":"drifted","messages":[{"role":"user","content":"compacted"},{"role":"assistant","content":[{"type":"tool_use","id":"uniq_2","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"uniq_2","content":"ok"}]}]}`)
	if got := after(follow2Drift); len(got) != 0 {
		t.Fatalf("same-prefix recapture after LRU eviction leaked fallback signature: %s", got)
	}

	// Management cache/clear must invalidate an active attempt started BEFORE clear.
	rInFlight := pluginapi.RequestInterceptRequest{
		RequestID: "clear-inflight", CallerScope: "u", Model: "m",
		SourceFormat: "claude", ToFormat: "claude",
		Metadata: map[string]any{"selected_auth_index": "abc"},
		Body:     []byte(`{"messages":[{"role":"user","content":"before-clear"}]}`),
	}
	after(rInFlight)
	_ = callManagement(t, http.MethodPost, "/v0/management/plugins/anthropic-relay-compat/cache/clear")
	capture("clear-inflight", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"t","signature":"sig-stale"},{"type":"tool_use","id":"call_stale","name":"f","input":{}}]}`), false)
	mu.Lock()
	if len(saved) != 0 || len(byTurn) != 0 {
		t.Fatalf("in-flight capture started before clear repopulated cache: saved=%d byTurn=%d", len(saved), len(byTurn))
	}
	mu.Unlock()
}
