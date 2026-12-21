package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestProvenanceConfigValidationAndDefaults(t *testing.T) {
	var cfg config
	if _, err := cfg.parseRules([]byte("rules: [{auth-indexes: [a], models: ['*']}]\n")); err != nil {
		t.Fatalf("default parse failed: %v", err)
	}
	if cfg.Limits.ProvenanceTTL != 168*time.Hour {
		t.Fatalf("want default provenance-ttl 168h, got %v", cfg.Limits.ProvenanceTTL)
	}
	if cfg.Limits.ProvenanceFlushInterval != 5*time.Minute {
		t.Fatalf("want default provenance-flush-interval 5m, got %v", cfg.Limits.ProvenanceFlushInterval)
	}
	if cfg.ProvenancePersistence != persistenceModeAuto {
		t.Fatalf("want default provenance-persistence auto, got %q", cfg.ProvenancePersistence)
	}

	// effectiveProvenanceTTL never expires earlier than cache-ttl.
	l := limits{TTL: 24 * time.Hour, ProvenanceTTL: 10 * time.Minute}
	if got := l.effectiveProvenanceTTL(); got != 24*time.Hour {
		t.Fatalf("want effectiveProvenanceTTL=24h when cache-ttl>provenance-ttl, got %v", got)
	}

	badConfigs := []string{
		"provenance-ttl: 30s\n",
		"provenance-ttl: 721h\n",
		"provenance-flush-interval: 5s\n",
		"provenance-flush-interval: 2h\n",
		"provenance-persistence: invalid\n",
		"provenance-file: \"bad\\npath\"\n",
	}
	for _, raw := range badConfigs {
		var c config
		if _, err := c.parseRules([]byte(raw)); err == nil {
			t.Fatalf("expected error for invalid config %q", raw)
		}
	}
}

func TestProvenanceTTLDecoupledFromHotCacheTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		configureTest(t, `
cache-ttl: 10s
provenance-ttl: 48h
provenance-persistence: off
cross-protocol-fallback: strict
rules:
  - auth-indexes: [vertex-prod]
    models: ['gemini-4-*']
`)
		nativeSig := fakeGeminiSig("decoupled-long-lived-vertex-sig")
		req1 := pluginapi.RequestInterceptRequest{
			RequestID:    "decouple-1",
			CallerScope:  "u-decouple",
			Model:        "gemini-4-neon",
			SourceFormat: "gemini",
			ToFormat:     "gemini",
			Metadata:     map[string]any{"selected_auth_index": "vertex-prod"},
			Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
		}
		after(req1)
		capture("decouple-1", []byte(`{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"plan"},{"functionCall":{"name":"ping","args":{}},"thoughtSignature":"`+nativeSig+`"}]},"finishReason":"STOP"}]}`), false)

		// Advance 6 hours: hot cache (10s) is long expired, but provenance (48h) stays valid!
		time.Sleep(6 * time.Hour)

		mu.Lock()
		sweepExpiredLocked("sweep-6h", time.Now())
		savedCnt := len(saved)
		cls := classifySigLocked(nativeSig, "vertex-prod", targetFormatGemini, "gemini-4-neon", time.Now())
		mu.Unlock()
		if savedCnt != 0 {
			t.Fatalf("expected hot saved cache expired after 6h, got %d", savedCnt)
		}
		if cls != sigClassLocal {
			t.Fatalf("expected provenance to remain sigClassLocal after 6h, got %v", cls)
		}

		// In strict mode, the verified local signature passes untouched without false scrubbing.
		req2 := req1
		req2.RequestID = "decouple-2"
		req2.Body = []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"functionCall":{"name":"ping","args":{}},"thoughtSignature":"` + nativeSig + `"}]},{"role":"user","parts":[{"functionResponse":{"name":"ping","response":{"ok":true}}}]}]}`)
		if got := after(req2); bytes.Contains(got, []byte(geminiBypassSentinel)) {
			t.Fatalf("strict mode must not scrub local signature within provenance-ttl: %s", got)
		}
	})
}

func TestProvenanceColdSnapshotSurvivesRestartWithoutPlaintextLeak(t *testing.T) {
	snapPath := filepath.Join(t.TempDir(), "nested", "provenance-v1.json")
	cfgYAML := fmt.Sprintf(`
cache-ttl: 30m
provenance-ttl: 168h
provenance-persistence: auto
provenance-file: %q
cross-protocol-fallback: strict
rules:
  - auth-indexes: [vertex-prod, claude-relay]
    models: ['*']
`, snapPath)
	configureTest(t, cfgYAML)
	t.Cleanup(shutdownReset)

	vertexSig := fakeGeminiSig("restart-native-vertex-signature-secret-123")
	claudeSig := fakeGeminiSig("restart-claude-relay-signature-secret-456")

	// 1. Capture native Vertex signature and Claude signature.
	rVtx := pluginapi.RequestInterceptRequest{
		RequestID:    "pers-vtx-1",
		CallerScope:  "u1",
		Model:        "gemini-4-neon",
		SourceFormat: "gemini",
		ToFormat:     "gemini",
		Metadata:     map[string]any{"selected_auth_index": "vertex-prod"},
		Body:         []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`),
	}
	after(rVtx)
	capture("pers-vtx-1", []byte(`{"candidates":[{"content":{"role":"model","parts":[{"thought":true,"text":"SECRET_THOUGHT_BODY"},{"functionCall":{"name":"search","args":{"q":"1"}},"thoughtSignature":"`+vertexSig+`"}]},"finishReason":"STOP"}]}`), false)

	rClaude := pluginapi.RequestInterceptRequest{
		RequestID:    "pers-cld-1",
		CallerScope:  "u1",
		Model:        "gemini-4-neon-cc-any",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Metadata:     map[string]any{"selected_auth_index": "claude-relay"},
		Body:         []byte(`{"messages":[{"role":"user","content":"hello"}]}`),
	}
	after(rClaude)
	capture("pers-cld-1", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"CLAUDE_SECRET_THOUGHT","signature":"`+claudeSig+`"},{"type":"tool_use","id":"t1","name":"search","input":{"q":"1"}}]}`), false)

	// 2. Graceful shutdown flushes provenance snapshot atomically to disk.
	shutdownReset()

	rawDisk, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("expected snapshot written on shutdown: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, errStat := os.Stat(snapPath)
		if errStat != nil {
			t.Fatalf("stat snapshot: %v", errStat)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("want snapshot perm 0600, got %#o", perm)
		}
	}
	// Security invariant: raw signatures and thought text MUST NEVER appear on disk!
	for _, forbidden := range []string{vertexSig, claudeSig, "SECRET_THOUGHT_BODY", "CLAUDE_SECRET_THOUGHT"} {
		if bytes.Contains(rawDisk, []byte(forbidden)) {
			t.Fatalf("plaintext secret %q leaked into provenance snapshot!", forbidden)
		}
	}

	// 3. Simulated cold restart: reload via MethodPluginRegister.
	configureTest(t, cfgYAML)

	// Verify strict mode trusts reloaded native Vertex signature (no false scrubbing).
	rVtx2 := rVtx
	rVtx2.RequestID = "pers-vtx-2"
	rVtx2.Body = []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]},{"role":"model","parts":[{"functionCall":{"name":"search","args":{"q":"1"}},"thoughtSignature":"` + vertexSig + `"}]},{"role":"user","parts":[{"functionResponse":{"name":"search","response":{"ok":true}}}]}]}`)
	if got := after(rVtx2); bytes.Contains(got, []byte(geminiBypassSentinel)) {
		t.Fatalf("reloaded native Vertex signature should stay trusted after restart, got: %s", got)
	}

	// Verify auto mode recognizes reloaded Claude signature as foreign when routed to Vertex!
	cfgAutoYAML := strings.Replace(cfgYAML, "cross-protocol-fallback: strict", "cross-protocol-fallback: auto", 1)
	configureTest(t, cfgAutoYAML)

	rSwitch := rVtx
	rSwitch.RequestID = "pers-switch-1"
	rSwitch.Body = []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]},{"role":"model","parts":[{"functionCall":{"name":"search","args":{"q":"1"}},"thoughtSignature":"` + claudeSig + `"}]},{"role":"user","parts":[{"functionResponse":{"name":"search","response":{"ok":true}}}]}]}`)
	gotSwitch := after(rSwitch)
	if len(gotSwitch) == 0 || bytes.Contains(gotSwitch, []byte(claudeSig)) || !bytes.Contains(gotSwitch, []byte(geminiBypassSentinel)) {
		t.Fatalf("auto mode after restart must recognize reloaded Claude provenance as foreign and scrub, got: %s", gotSwitch)
	}

	// Verify removed auth-index in config is NOT resurrected from disk snapshot.
	cfgNarrow := fmt.Sprintf(`
provenance-persistence: auto
provenance-file: %q
rules:
  - auth-indexes: [vertex-prod]
    models: ['*']
`, snapPath)
	configureTest(t, cfgNarrow)
	mu.Lock()
	clsNarrow := classifySigLocked(claudeSig, "claude-relay", targetFormatClaude, "gemini-4-neon-cc-any", time.Now())
	clsVtx := classifySigLocked(vertexSig, "vertex-prod", targetFormatGemini, "gemini-4-neon", time.Now())
	mu.Unlock()
	if clsNarrow != sigClassUnknown {
		t.Fatalf("removed auth-index provenance must not be resurrected from disk, got %v", clsNarrow)
	}
	if clsVtx != sigClassLocal {
		t.Fatalf("matching auth-index provenance should still load, got %v", clsVtx)
	}
}

func TestManagementProvenanceFlushAndCacheClearSyncsDisk(t *testing.T) {
	snapPath := filepath.Join(t.TempDir(), "prov.json")
	cfgYAML := fmt.Sprintf(`
provenance-persistence: auto
provenance-file: %q
provenance-ttl: 240h
provenance-flush-interval: 10m
rules:
  - auth-indexes: [vtx-1]
    models: ['*']
`, snapPath)
	configureTest(t, cfgYAML)
	t.Cleanup(shutdownReset)

	origModels, origFiles := fetchHostAuthModels, fetchHostAuthFiles
	fetchHostAuthModels = func() ([]pluginapi.HostAuthModels, error) { return nil, nil }
	fetchHostAuthFiles = func() ([]pluginapi.HostAuthFileEntry, error) { return nil, nil }
	t.Cleanup(func() {
		fetchHostAuthModels = origModels
		fetchHostAuthFiles = origFiles
	})

	sig := fakeGeminiSig("manual-flush-sig")
	mu.Lock()
	recordSigOwnerLocked([]string{sig}, "vtx-1", targetFormatGemini, "gemini-4-neon", time.Now().Add(240*time.Hour), time.Now())
	mu.Unlock()

	// Manual flush API writes immediately.
	flushResp := callManagement(t, http.MethodPost, managementProvFlushAbs)
	if flushResp.StatusCode != http.StatusOK {
		t.Fatalf("flush status=%d body=%s", flushResp.StatusCode, flushResp.Body)
	}
	var flushBody struct {
		Status  string `json:"status"`
		Flushed bool   `json:"flushed"`
		Entries int    `json:"entries"`
		Bytes   int64  `json:"bytes"`
	}
	if err := json.Unmarshal(flushResp.Body, &flushBody); err != nil {
		t.Fatalf("decode flush body: %v", err)
	}
	if flushBody.Status != "ok" || !flushBody.Flushed || flushBody.Entries != 1 || flushBody.Bytes <= 0 {
		t.Fatalf("unexpected flush response: %+v", flushBody)
	}

	// Status reflects persisted metadata & 16384 capacity.
	stResp := callManagement(t, http.MethodGet, managementStatusAbs)
	var st statusResponse
	if err := json.Unmarshal(stResp.Body, &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.Config.ProvenanceTTL != "240h" || st.Config.ProvenancePersistence != "auto" || st.Config.ProvenanceFlushInterval != "10m" {
		t.Fatalf("unexpected provenance config view: %+v", st.Config)
	}
	if !st.Runtime.ProvenanceStoreEnabled || st.Runtime.SigOwnerCap != 16384 || st.Runtime.ProvenanceDirty || st.Runtime.ProvenanceFileBytes <= 0 {
		t.Fatalf("unexpected provenance runtime view: %+v", st.Runtime)
	}

	// Clearing cache clears both memory and disk snapshot so restart does not resurrect it.
	clearResp := callManagement(t, http.MethodPost, managementCacheClearAbs)
	if clearResp.StatusCode != http.StatusOK {
		t.Fatalf("cache clear status=%d", clearResp.StatusCode)
	}
	configureTest(t, cfgYAML)
	mu.Lock()
	gotCount := len(sigOwner)
	mu.Unlock()
	if gotCount != 0 {
		t.Fatalf("cleared provenance must stay empty after restart, got %d", gotCount)
	}
}

func TestProvenanceStoreFailOpenOnSymlinkAndCorruptSnapshot(t *testing.T) {
	dir := t.TempDir()
	// 1. Corrupt JSON file -> fails open without blocking registration or in-memory operation.
	corruptPath := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	configureTest(t, fmt.Sprintf("provenance-file: %q\nrules: [{auth-indexes: [vtx], models: ['*']}]\n", corruptPath))
	t.Cleanup(shutdownReset)

	mu.Lock()
	loadErrCount := eventCounts["provenance_load_error"]
	lastErr := provLastError
	mu.Unlock()
	if loadErrCount == 0 || lastErr == "" {
		t.Fatalf("expected provenance_load_error recorded for corrupt snapshot, count=%d err=%q", loadErrCount, lastErr)
	}

	// 2. Symlink path rejected cleanly on flush (Unix/macOS).
	if runtime.GOOS != "windows" {
		realTarget := filepath.Join(dir, "real.json")
		if err := os.WriteFile(realTarget, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(dir, "link.json")
		if err := os.Symlink(realTarget, linkPath); err == nil {
			configureTest(t, fmt.Sprintf("provenance-file: %q\nrules: [{auth-indexes: [vtx], models: ['*']}]\n", linkPath))
			mu.Lock()
			recordSigOwnerLocked([]string{fakeGeminiSig("symlink-test-sig")}, "vtx", targetFormatGemini, "gemini-4-neon", time.Now().Add(time.Hour), time.Now())
			mu.Unlock()
			resp := callManagement(t, http.MethodPost, managementProvFlushAbs)
			if resp.StatusCode != http.StatusInternalServerError {
				t.Fatalf("expected symlink flush rejected with 500, got %d body=%s", resp.StatusCode, resp.Body)
			}
		}
	}
}

func TestResolveDefaultProvenancePathEnvOverride(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "custom-env-prov.json")
	t.Setenv(provenanceEnvFileKey, custom)
	got, err := resolveDefaultProvenancePath()
	if err != nil {
		t.Fatalf("resolveDefaultProvenancePath failed: %v", err)
	}
	want, _ := filepath.Abs(custom)
	if got != want {
		t.Fatalf("want %q, got %q", want, got)
	}
}

func TestProvenanceConcurrentWritesFlushAndShutdownRaceFree(t *testing.T) {
	snapPath := filepath.Join(t.TempDir(), "race-prov.json")
	configureTest(t, fmt.Sprintf(`
provenance-persistence: auto
provenance-file: %q
provenance-flush-interval: 10s
rules:
  - auth-indexes: [vtx-race]
    models: ['*']
`, snapPath))
	t.Cleanup(shutdownReset)

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				sig := fakeGeminiSig(fmt.Sprintf("race-sig-%d-%d", worker, i))
				now := time.Now()
				mu.Lock()
				recordSigOwnerLocked([]string{sig}, "vtx-race", targetFormatGemini, "gemini-4-neon", now.Add(24*time.Hour), now)
				_ = classifySigLocked(sig, "vtx-race", targetFormatGemini, "gemini-4-neon", now)
				mu.Unlock()
				if i%10 == 0 {
					_, _, _, _ = flushProvenanceSnapshot("manual")
				}
			}
		}(g)
	}
	wg.Wait()
	shutdownReset()

	// Reload and confirm all 240 unique signatures survived intact.
	configureTest(t, fmt.Sprintf(`
provenance-persistence: auto
provenance-file: %q
rules:
  - auth-indexes: [vtx-race]
    models: ['*']
`, snapPath))
	mu.Lock()
	count := len(sigOwner)
	mu.Unlock()
	if count != 240 {
		t.Fatalf("expected 240 persisted provenance entries after concurrent race test, got %d", count)
	}
}
