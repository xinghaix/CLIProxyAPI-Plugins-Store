package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func assertActiveCounters(t *testing.T) {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	var trans, dStream, dNon int32
	for _, a := range active {
		if a.link != nil {
			if a.link.normalized {
				trans++
			}
		} else if a.stream {
			dStream++
		} else {
			dNon++
		}
	}
	if got := activeTotal.Load(); got != int32(len(active)) {
		t.Fatalf("activeTotal=%d want %d", got, len(active))
	}
	if got := activeTranslated.Load(); got != trans {
		t.Fatalf("activeTranslated=%d want %d", got, trans)
	}
	if got := activeDirectStream.Load(); got != dStream {
		t.Fatalf("activeDirectStream=%d want %d", got, dStream)
	}
	if got := activeDirectNonStream.Load(); got != dNon {
		t.Fatalf("activeDirectNonStream=%d want %d", got, dNon)
	}
}

func TestSchemaV13CapabilitiesAndConfigDefaults(t *testing.T) {
	raw, _ := json.Marshal(lifecycleRequest{SchemaVersion: pluginabi.SchemaVersion, ConfigYAML: []byte(`{}`)})
	res, err := handleMethod(pluginabi.MethodPluginRegister, raw)
	if err != nil {
		t.Fatalf("register failed: %v", err)
	}
	var env struct {
		OK     bool `json:"ok"`
		Result struct {
			Metadata     pluginapi.Metadata `json:"metadata"`
			Capabilities map[string]bool    `json:"capabilities"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res, &env); err != nil || !env.OK {
		t.Fatalf("bad register envelope: err=%v raw=%s", err, res)
	}
	for _, capName := range []string{
		"request_interceptor_omit_body_before",
		"response_interceptor_omit_request_bodies",
		"stream_chunk_omit_request_bodies_on_header_init",
		"management_api",
	} {
		if !env.Result.Capabilities[capName] {
			t.Errorf("missing required capability %q in %v", capName, env.Result.Capabilities)
		}
	}
	if env.Result.Metadata.Name != "Anthropic Relay Compat" {
		t.Errorf("unexpected metadata name: %q", env.Result.Metadata.Name)
	}
	if env.Result.Metadata.GitHubRepository != "https://github.com/xinghaix/CLIProxyAPI-Plugins-Store/tree/main/plugins/anthropic-relay-compat" {
		t.Errorf("unexpected metadata repository: %q", env.Result.Metadata.GitHubRepository)
	}
	if !strings.HasSuffix(env.Result.Metadata.Logo, "/plugins/anthropic-relay-compat/assets/logo.svg") {
		t.Errorf("unexpected metadata logo: %q", env.Result.Metadata.Logo)
	}
	defaults := map[string]any{}
	for _, f := range env.Result.Metadata.ConfigFields {
		defaults[f.Name] = f.Default
	}
	if defaults["diagnostics"] != false {
		t.Errorf("diagnostics default = %#v, want false", defaults["diagnostics"])
	}
	if defaults["capture-timeout"] != "15m" {
		t.Errorf("capture-timeout default = %#v, want 15m", defaults["capture-timeout"])
	}
	if defaults["cache-ttl"] != "30m" {
		t.Errorf("cache-ttl default = %#v, want 30m", defaults["cache-ttl"])
	}
	if defaults["max-response-kib"] != float64(2048) {
		t.Errorf("max-response-kib default = %#v, want 2048", defaults["max-response-kib"])
	}
	if _, ok := defaults["rules"].([]any); !ok {
		t.Errorf("rules default = %#v, want []", defaults["rules"])
	}
}

func TestCacheLRUEviction(t *testing.T) {
	var out bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(prev)

	configureTest(t, "diagnostics: true\nrules: [{auth-indexes: [abc], models: ['*']}]")
	makeTurn1 := func(i int) pluginapi.RequestInterceptRequest {
		return pluginapi.RequestInterceptRequest{
			RequestID:    fmt.Sprintf("req-%d", i),
			CallerScope:  fmt.Sprintf("caller-%d", i),
			Model:        "m",
			SourceFormat: "claude",
			ToFormat:     "claude",
			Stream:       false,
			Metadata:     map[string]any{"selected_auth_index": "abc"},
			Body:         []byte(fmt.Sprintf(`{"messages":[{"role":"user","content":"prompt-%d"}]}`, i)),
		}
	}
	makeTurn2 := func(i int) pluginapi.RequestInterceptRequest {
		r := makeTurn1(i)
		r.RequestID = fmt.Sprintf("replay-%d", i)
		r.Body = []byte(fmt.Sprintf(`{"messages":[{"role":"user","content":"prompt-%d"},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`, i))
		return r
	}
	captureOne := func(i int) {
		t.Helper()
		r := makeTurn1(i)
		after(r)
		resp := fmt.Sprintf(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"th","signature":"sig-%d"},{"type":"tool_use","id":"t1","name":"f","input":{}}]}`, i)
		capture(r.RequestID, []byte(resp), false)
	}

	for i := 0; i < maxSavedEntries; i++ {
		captureOne(i)
	}
	if len(saved) != maxSavedEntries {
		t.Fatalf("len(saved)=%d want %d", len(saved), maxSavedEntries)
	}
	// Refresh entry 0 via replay hit so entry 1 becomes LRU.
	if restored := after(makeTurn2(0)); !bytes.Contains(restored, []byte(`"signature":"sig-0"`)) {
		t.Fatalf("expected entry 0 hit before eviction, got %s", restored)
	}
	// Delete the in-flight attempt created by makeTurn2(0).
	mu.Lock()
	deleteActiveLocked("replay-0")
	mu.Unlock()

	// Insert 2 more entries (maxSavedEntries, maxSavedEntries+1); entries 1 and 2 must be evicted, 0 and the new entries must survive.
	captureOne(maxSavedEntries)
	captureOne(maxSavedEntries + 1)
	if len(saved) != maxSavedEntries {
		t.Fatalf("len(saved)=%d want %d after LRU eviction", len(saved), maxSavedEntries)
	}
	if !bytes.Contains(out.Bytes(), []byte("event=cache_evicted")) {
		t.Fatalf("expected cache_evicted diagnostic, got %s", out.String())
	}
	if restored := after(makeTurn2(0)); !bytes.Contains(restored, []byte(`"signature":"sig-0"`)) {
		t.Fatalf("refreshed entry 0 should survive LRU eviction")
	}
	if restored := after(makeTurn2(1)); len(restored) != 0 {
		t.Fatalf("stale entry 1 should have been evicted")
	}
	newestSig := fmt.Sprintf(`"signature":"sig-%d"`, maxSavedEntries+1)
	if restored := after(makeTurn2(maxSavedEntries + 1)); !bytes.Contains(restored, []byte(newestSig)) {
		t.Fatalf("newest entry %d should be present after LRU eviction", maxSavedEntries+1)
	}
	assertActiveCounters(t)
}

func TestStreamEarlyBailoutOnPlainTextResponse(t *testing.T) {
	var out bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(prev)

	configureTest(t, "diagnostics: true\nrules: [{auth-indexes: [abc], models: ['*']}]")
	r := pluginapi.RequestInterceptRequest{
		RequestID:    "plain-1",
		CallerScope:  "u",
		Model:        "m",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Stream:       true,
		Metadata:     map[string]any{"selected_auth_index": "abc"},
		Body:         []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
	}
	after(r)
	assertActiveCounters(t)
	chunk("plain-1", []byte("data: {\"type\":\"message_start\"}\n\n"))
	if active["plain-1"] == nil {
		t.Fatal("attempt should remain active after message_start")
	}
	// Index 0 is plain text (not thinking): plugin must bail out immediately instead of buffering all deltas.
	chunk("plain-1", []byte("data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
	if active["plain-1"] != nil {
		t.Fatal("attempt should bail out immediately when index 0 is not thinking")
	}
	if !bytes.Contains(out.Bytes(), []byte("event=no_signed_tool")) {
		t.Fatalf("expected no_signed_tool on early bailout, got %s", out.String())
	}
	assertActiveCounters(t)
}

func TestFastResponseTransformScannerAllAlignments(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [abc], models: ['*']}]")
	for padLen := 0; padLen < 3; padLen++ {
		t.Run(fmt.Sprintf("align-%d", padLen), func(t *testing.T) {
			pad := strings.Repeat("p", padLen)
			reqID := fmt.Sprintf("tr-%d", padLen)
			r := pluginapi.RequestInterceptRequest{
				RequestID:    reqID,
				CallerScope:  fmt.Sprintf("scope-%d", padLen),
				ToFormat:     "claude",
				SourceFormat: "openai",
				Model:        "m",
				Stream:       true,
				Metadata:     map[string]any{"selected_auth_index": "abc"},
				Body:         []byte(fmt.Sprintf(`{"extra":%q,"tools":[{"type":"function","function":{"name":"f","description":"desc"}}],"messages":[{"role":"user","content":"go"}]}`, pad)),
			}
			src := after(r)
			if len(src) == 0 {
				t.Fatal("expected bridged request")
			}
			var parsed struct {
				Tools []struct{ Function struct{ Description string } }
			}
			if err := json.Unmarshal(src, &parsed); err != nil || len(parsed.Tools) != 1 {
				t.Fatalf("bad bridged payload: %v", err)
			}
			descJSON, _ := json.Marshal(parsed.Tools[0].Function.Description)
			normBody := []byte(`{"tools":[{"name":"f","description":` + string(descJSON) + `}],"messages":[{"role":"user","content":"go"}]}`)
			_ = callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
				FromFormat: "openai", ToFormat: "claude", Model: "m", Stream: true, Body: normBody,
			})
			assertActiveCounters(t)

			// Interleave non-data lines (event: / blank) + data lines with large TranslatedRequest.
			largeTrash := bytes.Repeat([]byte("z"), 64<<10)
			lines := []string{
				"event: message_start",
				`data: {"type":"message_start"}`,
				"",
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"thought"}}`,
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-align-` + fmt.Sprint(padLen) + `"}}`,
				`data: {"type":"content_block_stop","index":0}`,
				`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"c1","name":"f","input":{}}}`,
				`data: {"type":"content_block_stop","index":1}`,
				"event: message_stop",
				`data: {"type":"message_stop"}`,
			}
			for _, line := range lines {
				callPluginJSON(t, pluginabi.MethodResponseNormalizeBefore, pluginapi.ResponseTransformRequest{
					FromFormat:        "claude",
					ToFormat:          "openai",
					Model:             "m",
					Stream:            true,
					OriginalRequest:   src,
					TranslatedRequest: largeTrash,
					Body:              []byte(line),
				})
			}
			assertActiveCounters(t)

			// Turn 2: verify signature restored.
			r.RequestID = reqID + "-2"
			src2 := after(r)
			if err := json.Unmarshal(src2, &parsed); err != nil {
				t.Fatalf("bad bridged payload turn 2: %v", err)
			}
			descJSON2, _ := json.Marshal(parsed.Tools[0].Function.Description)
			turn2Body := []byte(`{"tools":[{"name":"f","description":` + string(descJSON2) + `}],"messages":[{"role":"user","content":"go"},{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"OK"}]}]}`)
			out2 := callPluginJSON(t, pluginabi.MethodRequestNormalize, pluginapi.RequestTransformRequest{
				FromFormat: "openai", ToFormat: "claude", Model: "m", Stream: true, Body: turn2Body,
			})
			wantSig := fmt.Sprintf(`"signature":"sig-align-%d"`, padLen)
			if !bytes.Contains(out2, []byte(wantSig)) {
				t.Fatalf("missing %s in %s", wantSig, out2)
			}
		})
	}
}

func TestDecodeRejectsTrailingTokens(t *testing.T) {
	var m obj
	if decode([]byte(`{"a":1}{}`), &m) {
		t.Fatal("decode accepted trailing JSON object")
	}
	if decode([]byte(`{"a":1} junk`), &m) {
		t.Fatal("decode accepted trailing garbage")
	}
	if !decode([]byte("{\"a\":1} \n	 "), &m) {
		t.Fatal("decode rejected valid JSON with trailing whitespace")
	}
}

func TestAmbiguousCaptureReclaimsSavedBytes(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [abc], models: ['*']}]")
	r := pluginapi.RequestInterceptRequest{
		RequestID: "dup-1", CallerScope: "u", Model: "m", SourceFormat: "claude", ToFormat: "claude",
		Metadata: map[string]any{"selected_auth_index": "abc"},
		Body:     []byte(`{"messages":[{"role":"user","content":"same"}]}`),
	}
	resp := []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"hello","signature":"sig1"},{"type":"tool_use","id":"t1","name":"f","input":{}}]}`)
	after(r)
	capture("dup-1", resp, false)
	if len(saved) != 1 || savedBytes <= 0 {
		t.Fatalf("expected 1 saved entry with positive bytes, got len=%d bytes=%d", len(saved), savedBytes)
	}
	r.RequestID = "dup-2"
	after(r)
	capture("dup-2", resp, false)
	if len(saved) != 0 || savedBytes != 0 {
		t.Fatalf("ambiguous capture leaked savedBytes: len=%d savedBytes=%d", len(saved), savedBytes)
	}
	assertActiveCounters(t)
}

func TestSSEParserRejectsMismatchedDeltaType(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [abc], models: ['*']}]")
	r := pluginapi.RequestInterceptRequest{
		RequestID: "bad-delta", CallerScope: "u", Model: "m", SourceFormat: "claude", ToFormat: "claude", Stream: true,
		Metadata: map[string]any{"selected_auth_index": "abc"},
		Body:     []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
	}
	after(r)
	chunk("bad-delta", []byte("data: {\"type\":\"message_start\"}\n\n"))
	chunk("bad-delta", []byte("data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"))
	chunk("bad-delta", []byte("data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"wrong\"}}\n\n"))
	if active["bad-delta"] != nil {
		t.Fatal("mismatched delta type should abort attempt immediately")
	}
	assertActiveCounters(t)
}

func TestConcurrentLifecycleAndStatusRace(t *testing.T) {
	configureTest(t, "rules: [{auth-indexes: [abc], models: ['*']}]")
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				reqID := fmt.Sprintf("g-%d-%d", id, j)
				r := pluginapi.RequestInterceptRequest{
					RequestID: reqID, CallerScope: fmt.Sprintf("u-%d", id), Model: "m",
					SourceFormat: "claude", ToFormat: "claude", Stream: true,
					Metadata: map[string]any{"selected_auth_index": "abc"},
					Body:     []byte(`{"messages":[{"role":"user","content":"go"}]}`),
				}
				after(r)
				chunk(reqID, []byte("data: {\"type\":\"message_start\"}\n\n"))
				chunk(reqID, []byte("data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n"))
				chunk(reqID, []byte("data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"s\"}}\n\n"))
				chunk(reqID, []byte("data: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))
				chunk(reqID, []byte("data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t1\",\"name\":\"f\",\"input\":{}}}\n\n"))
				chunk(reqID, []byte("data: {\"type\":\"content_block_stop\",\"index\":1}\n\n"))
				chunk(reqID, []byte("data: {\"type\":\"message_stop\"}\n\n"))
				_ = buildStatus(nil)
			}
		}(i)
	}
	wg.Wait()
	assertActiveCounters(t)
}
