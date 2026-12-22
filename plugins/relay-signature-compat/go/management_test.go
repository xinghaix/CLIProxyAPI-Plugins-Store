package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func callManagement(t *testing.T, method, reqPath string) managementResponse {
	t.Helper()
	raw, _ := json.Marshal(managementRequest{
		Method: method,
		Path:   reqPath,
	})
	res, err := handleMethod(pluginabi.MethodManagementHandle, raw)
	if err != nil {
		t.Fatalf("management.handle(%s %s) err=%v", method, reqPath, err)
	}
	var env envelope
	if err := json.Unmarshal(res, &env); err != nil || !env.OK {
		t.Fatalf("management.handle(%s %s) bad envelope: err=%v res=%s", method, reqPath, err, res)
	}
	var out managementResponse
	if err := json.Unmarshal(env.Result, &out); err != nil {
		t.Fatalf("decode managementResponse: %v", err)
	}
	return out
}

func TestManagementRegistrationAndEmbeddedPage(t *testing.T) {
	res, err := handleMethod(pluginabi.MethodManagementRegister, []byte(`{}`))
	if err != nil {
		t.Fatalf("management.register failed: %v", err)
	}
	var env envelope
	if err := json.Unmarshal(res, &env); err != nil || !env.OK {
		t.Fatalf("bad envelope: %s", res)
	}
	var reg managementRegistrationResponse
	if err := json.Unmarshal(env.Result, &reg); err != nil {
		t.Fatalf("decode management registration: %v", err)
	}
	if len(reg.Resources) != 1 || reg.Resources[0].Path != "/app" || reg.Resources[0].Menu == "" {
		t.Fatalf("unexpected resources: %+v", reg.Resources)
	}
	routeSet := map[string]bool{}
	for _, r := range reg.Routes {
		routeSet[r.Method+" "+r.Path] = true
	}
	for _, want := range []string{
		"GET /plugins/relay-signature-compat/status",
		"GET /plugins/relay-signature-compat/events/wait",
		"POST /plugins/relay-signature-compat/cache/clear",
		"POST /plugins/relay-signature-compat/diagnostics/reset",
		"POST /plugins/relay-signature-compat/provenance/flush",
	} {
		if !routeSet[want] {
			t.Errorf("missing management route %q in %v", want, routeSet)
		}
	}

	page := callManagement(t, http.MethodGet, "/v0/resource/plugins/relay-signature-compat/app")
	if page.StatusCode != http.StatusOK {
		t.Fatalf("page status=%d", page.StatusCode)
	}
	if ct := page.Headers.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("unexpected content-type: %q", ct)
	}
	if csp := page.Headers.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self'") || !strings.Contains(csp, "script-src 'sha256-") || strings.Contains(csp, "script-src 'unsafe-inline'") {
		t.Fatalf("missing hash-pinned strict CSP: %q", csp)
	}
	if !bytes.Contains(page.Body, []byte("enc::v2::")) || !bytes.Contains(page.Body, []byte("enc::v1::")) {
		t.Fatal("management page missing CPAMC enc::v2:: / enc::v1:: auth support")
	}
	if !bytes.Contains(page.Body, []byte(`const PLUGIN_ID = "relay-signature-compat"`)) || !bytes.Contains(page.Body, []byte("/v0/management/plugins/${PLUGIN_ID}/status")) || !bytes.Contains(page.Body, []byte("/v0/management/plugins/${PLUGIN_ID}/events/wait")) {
		t.Fatal("management page missing status or live push endpoint wiring")
	}
	if !bytes.Contains(page.Body, []byte("extractRedactedProviderKeys")) || !bytes.Contains(page.Body, []byte("maskApiKey")) {
		t.Fatal("management page missing in-memory API key redaction helpers")
	}
	if !bytes.Contains(page.Body, []byte("cross-protocol-fallback")) || !bytes.Contains(page.Body, []byte("opt-fallback")) {
		t.Fatal("management page missing cross-protocol-fallback controls")
	}
	for _, token := range []string{"provenance-persistence", "provenance-ttl", "provenance-flush-interval", "provenance-file", "btn-flush-prov"} {
		if !bytes.Contains(page.Body, []byte(token)) {
			t.Fatalf("management page missing provenance persistence control %q", token)
		}
	}
	if !bytes.Contains(page.Body, []byte("refreshCredentialsOnly")) || !bytes.Contains(page.Body, []byte("credFilterDisabled")) {
		t.Fatal("management page missing credential refresh / disabled filter controls")
	}
	if bytes.Contains(page.Body, []byte("manualIdxPlaceholder")) {
		t.Fatal("management page should not render manual auth-index input box")
	}
	if bytes.Contains(page.Body, []byte(`id="lang-select"`)) || bytes.Contains(page.Body, []byte(`id="theme-select"`)) {
		t.Fatal("management page must inherit CPAMC native theme & language without redundant plugin switchers")
	}
	for _, token := range []string{`cli-proxy-theme`, `cli-proxy-language`, `data-theme="white"`, `data-theme="dark"`, `MutationObserver`, `events_page_size`} {
		if !bytes.Contains(page.Body, []byte(token)) {
			t.Fatalf("management page missing native CPAMC bridge / pagination token %q", token)
		}
	}
}

func TestManagementStatusEventPagination(t *testing.T) {
	configureTest(t, "diagnostics: false\n")
	_ = callManagement(t, http.MethodPost, "/v0/management/plugins/relay-signature-compat/diagnostics/reset")

	origModels, origFiles := fetchHostAuthModels, fetchHostAuthFiles
	fetchHostAuthModels = func() ([]pluginapi.HostAuthModels, error) { return nil, nil }
	fetchHostAuthFiles = func() ([]pluginapi.HostAuthFileEntry, error) { return nil, nil }
	t.Cleanup(func() {
		fetchHostAuthModels = origModels
		fetchHostAuthFiles = origFiles
	})

	for i := 0; i < 45; i++ {
		ev := "cache_hit"
		if i%3 == 1 {
			ev = "captured"
		} else if i%3 == 2 {
			ev = "ineligible_target_format"
		}
		trace(fmt.Sprintf("req-%02d", i), ev)
	}

	callStatus := func(reqPath string, query url.Values) statusResponse {
		t.Helper()
		rawReq, _ := json.Marshal(managementRequest{
			Method: http.MethodGet,
			Path:   reqPath,
			Query:  query,
		})
		res, err := handleMethod(pluginabi.MethodManagementHandle, rawReq)
		if err != nil {
			t.Fatalf("management.handle err=%v", err)
		}
		var env envelope
		if err := json.Unmarshal(res, &env); err != nil || !env.OK {
			t.Fatalf("bad envelope: err=%v res=%s", err, res)
		}
		var out managementResponse
		if err := json.Unmarshal(env.Result, &out); err != nil || out.StatusCode != http.StatusOK {
			t.Fatalf("unexpected response: err=%v status=%d", err, out.StatusCode)
		}
		var st statusResponse
		if err := json.Unmarshal(out.Body, &st); err != nil {
			t.Fatalf("decode statusResponse: %v", err)
		}
		return st
	}

	// 1. Omitted page_size preserves full backward compatibility
	full := callStatus(managementStatusAbs, nil)
	if len(full.Events) != 45 || full.EventsTotal != 45 || full.EventsTotalPages != 1 {
		t.Fatalf("expected all 45 events without page_size, got len=%d total=%d pages=%d", len(full.Events), full.EventsTotal, full.EventsTotalPages)
	}

	// 2. First page with page_size=20 returns only 20 items (newest first)
	p1 := callStatus(managementStatusAbs, url.Values{"events_page": {"1"}, "events_page_size": {"20"}})
	if len(p1.Events) != 20 || p1.EventsTotal != 45 || p1.EventsPage != 1 || p1.EventsTotalPages != 3 {
		t.Fatalf("page 1 mismatch: len=%d total=%d page=%d pages=%d", len(p1.Events), p1.EventsTotal, p1.EventsPage, p1.EventsTotalPages)
	}
	if p1.Events[0].RequestHash != requestDigestHex("req-44") {
		t.Fatalf("expected newest event first, got %q", p1.Events[0].RequestHash)
	}

	// 3. Out-of-range page clamps to last page
	pLast := callStatus(managementStatusAbs, url.Values{"events_page": {"99"}, "events_page_size": {"20"}})
	if len(pLast.Events) != 5 || pLast.EventsPage != 3 || pLast.EventsTotalPages != 3 {
		t.Fatalf("clamped last page mismatch: len=%d page=%d pages=%d", len(pLast.Events), pLast.EventsPage, pLast.EventsTotalPages)
	}

	// 4. Category filter ("skip") paginates after filtering
	pSkip := callStatus(managementStatusAbs, url.Values{"events_page": {"2"}, "events_page_size": {"10"}, "events_category": {"skip"}})
	if pSkip.EventsTotal != 15 || len(pSkip.Events) != 5 || pSkip.EventsPage != 2 || pSkip.EventsTotalPages != 2 {
		t.Fatalf("skip filter mismatch: len=%d total=%d page=%d pages=%d", len(pSkip.Events), pSkip.EventsTotal, pSkip.EventsPage, pSkip.EventsTotalPages)
	}
	for _, ev := range pSkip.Events {
		if ev.Event != "ineligible_target_format" {
			t.Fatalf("unexpected non-skip event %q", ev.Event)
		}
	}

	// 5. Embedded query string in Path + events_q filter
	pQ := callStatus(managementStatusRel+"?events_page=1&events_page_size=10&events_q=captured", nil)
	if pQ.EventsTotal != 15 || len(pQ.Events) != 10 {
		t.Fatalf("query filter mismatch: total=%d len=%d", pQ.EventsTotal, len(pQ.Events))
	}

	// 6. Invalid / non-positive / oversized page & page_size clamping
	pBad := callStatus(managementStatusAbs, url.Values{"events_page": {"-3"}, "events_page_size": {"0"}})
	if pBad.EventsPage != 1 || pBad.EventsPageSize != 20 || len(pBad.Events) != 20 {
		t.Fatalf("invalid page/size fallback mismatch: page=%d size=%d len=%d", pBad.EventsPage, pBad.EventsPageSize, len(pBad.Events))
	}
	pHuge := callStatus(managementStatusAbs, url.Values{"events_page": {"abc"}, "events_page_size": {"9999"}})
	if pHuge.EventsPage != 1 || pHuge.EventsPageSize != recentEventsCap || len(pHuge.Events) != 45 {
		t.Fatalf("oversized page_size clamp mismatch: page=%d size=%d len=%d", pHuge.EventsPage, pHuge.EventsPageSize, len(pHuge.Events))
	}

	// 7. Empty filtered result set
	pEmpty := callStatus(managementStatusAbs, url.Values{"events_page": {"1"}, "events_page_size": {"20"}, "events_q": {"nonexistent-event-xyz"}})
	if pEmpty.EventsTotal != 0 || len(pEmpty.Events) != 0 || pEmpty.EventsPage != 1 || pEmpty.EventsTotalPages != 1 {
		t.Fatalf("empty filter mismatch: total=%d len=%d page=%d pages=%d", pEmpty.EventsTotal, len(pEmpty.Events), pEmpty.EventsPage, pEmpty.EventsTotalPages)
	}

	// 8. req.Query takes precedence over embedded Path query
	pPrec := callStatus(managementStatusRel+"?events_page=2&events_page_size=5", url.Values{"events_page": {"1"}, "events_page_size": {"7"}})
	if pPrec.EventsPage != 1 || pPrec.EventsPageSize != 7 || len(pPrec.Events) != 7 {
		t.Fatalf("req.Query precedence mismatch: page=%d size=%d len=%d", pPrec.EventsPage, pPrec.EventsPageSize, len(pPrec.Events))
	}
}

func TestSanitizeBaseURL(t *testing.T) {
	if got := sanitizeBaseURL("https://user:secret@relay.example.com:8443/v1?token=abc#frag"); got != "https://relay.example.com:8443" {
		t.Fatalf("sanitizeBaseURL leaked credentials/query: %q", got)
	}
	if got := sanitizeBaseURL("javascript:alert(1)"); got != "" {
		t.Fatalf("sanitizeBaseURL accepted unsafe scheme: %q", got)
	}
}

func TestManagementStatusCredentialsAndCacheClear(t *testing.T) {
	prevModels := fetchHostAuthModels
	prevFiles := fetchHostAuthFiles
	defer func() {
		fetchHostAuthModels = prevModels
		fetchHostAuthFiles = prevFiles
	}()

	fetchHostAuthModels = func() ([]pluginapi.HostAuthModels, error) {
		return []pluginapi.HostAuthModels{
			{ID: "claude:apikey:secret-label-token", AuthIndex: "idx-api-1", Provider: "claude", Models: []string{"claude-sonnet-4-5", "gemini-4-neon-cc-format"}},
			{ID: "claude-oauth.json", AuthIndex: "idx-oauth-1", Provider: "claude", Models: []string{"claude-opus-4-6"}},
			{ID: "codex-oauth.json", AuthIndex: "idx-codex-1", Provider: "codex", Models: []string{"gpt-5"}},
		}, nil
	}
	fetchHostAuthFiles = func() ([]pluginapi.HostAuthFileEntry, error) {
		return []pluginapi.HostAuthFileEntry{
			{ID: "claude-oauth.json", AuthIndex: "idx-oauth-1", Provider: "claude", Label: "secret-file-label", Email: "user@example.com", BaseURL: "https://u:pw@relay.example.com/v1?k=secret", Status: "active", Source: "file"},
		}, nil
	}

	configureTest(t, "diagnostics: false\nrules:\n  - auth-indexes: [idx-api-1, idx-missing, idx-codex-1]\n    models: ['claude-*', 'gemini-4-neon-cc-format']\n")
	// Clear prior tests' in-memory counters so this test measures a clean delta.
	_ = callManagement(t, http.MethodPost, "/v0/management/plugins/relay-signature-compat/diagnostics/reset")
	// Exercise one capture so counters, events and saved cache are populated.
	r := pluginapi.RequestInterceptRequest{
		RequestID:    "secret-req-id",
		CallerScope:  "secret-caller",
		Model:        "claude-sonnet-4-5",
		SourceFormat: "claude",
		ToFormat:     "claude",
		Stream:       false,
		Metadata:     map[string]any{"selected_auth_index": "idx-api-1"},
		Body:         []byte(`{"messages":[{"role":"user","content":"secret-prompt"}]}`),
	}
	after(r)
	capture("secret-req-id", []byte(`{"type":"message","role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"secret-thinking","signature":"secret-signature"},{"type":"tool_use","id":"t1","name":"lookup","input":{}}]}`), false)

	resp := callManagement(t, http.MethodGet, "/v0/management/plugins/relay-signature-compat/status")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status HTTP %d: %s", resp.StatusCode, resp.Body)
	}
	// Never leak raw request IDs, prompts, thinking, signatures, raw credential IDs, or URL tokens into management status.
	for _, secret := range []string{"secret-req-id", "secret-caller", "secret-prompt", "secret-thinking", "secret-signature", "secret-label-token", "secret-file-label", "u:pw", "k=secret"} {
		if bytes.Contains(resp.Body, []byte(secret)) {
			t.Fatalf("status response leaked secret %q: %s", secret, resp.Body)
		}
	}
	var payload statusResponse
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		t.Fatalf("decode statusResponse: %v", err)
	}
	if payload.Version != pluginVersion {
		t.Errorf("version=%q want %q", payload.Version, pluginVersion)
	}
	if payload.Runtime.SavedCount != 1 || payload.Runtime.SavedBytes <= 0 {
		t.Errorf("unexpected saved runtime: %+v", payload.Runtime)
	}
	if payload.Counters["rule_hit"] != 1 || payload.Counters["captured"] != 1 {
		t.Errorf("unexpected counters: %+v", payload.Counters)
	}
	if len(payload.Events) < 2 {
		t.Errorf("expected sanitized ring-buffer events even when stderr diagnostics is off, got %+v", payload.Events)
	}
	// Verify both Claude API key and OAuth credentials are present, plus warning for orphaned + non-Claude indexes.
	credByIdx := map[string]credentialView{}
	for _, c := range payload.Credentials {
		credByIdx[c.AuthIndex] = c
	}
	if c, ok := credByIdx["idx-api-1"]; !ok || c.Kind != "api_key" || len(c.Models) != 2 {
		t.Errorf("missing/wrong claude api_key credential: %+v", c)
	}
	if c, ok := credByIdx["idx-oauth-1"]; !ok || c.Kind != "oauth" || c.Email != "user@example.com" {
		t.Errorf("missing/wrong claude oauth credential: %+v", c)
	}
	hasOrphan, hasNonClaude := false, false
	for _, w := range payload.Warnings {
		if w.Code == "orphaned_auth_index" && strings.Contains(w.Detail, "idx-missing") {
			hasOrphan = true
		}
		if w.Code == "unsupported_auth_index" && strings.Contains(w.Detail, "idx-codex-1") {
			hasNonClaude = true
		}
	}
	if !hasOrphan || !hasNonClaude {
		t.Errorf("missing expected warnings: %+v", payload.Warnings)
	}

	// Clear cache via management route.
	clr := callManagement(t, http.MethodPost, "/v0/management/plugins/relay-signature-compat/cache/clear")
	if clr.StatusCode != http.StatusOK {
		t.Fatalf("cache clear HTTP %d: %s", clr.StatusCode, clr.Body)
	}
	if len(saved) != 0 {
		t.Fatalf("cache not cleared: len(saved)=%d", len(saved))
	}

	// Reset diagnostics counters and ring buffer.
	rst := callManagement(t, http.MethodPost, "/v0/management/plugins/relay-signature-compat/diagnostics/reset")
	if rst.StatusCode != http.StatusOK {
		t.Fatalf("diagnostics reset HTTP %d: %s", rst.StatusCode, rst.Body)
	}
	resp2 := callManagement(t, http.MethodGet, "/v0/management/plugins/relay-signature-compat/status")
	var payload2 statusResponse
	if err := json.Unmarshal(resp2.Body, &payload2); err != nil {
		t.Fatalf("decode statusResponse after reset: %v", err)
	}
	if len(payload2.Events) != 0 || len(payload2.Counters) != 0 {
		t.Errorf("diagnostics not reset: counters=%v events=%d", payload2.Counters, len(payload2.Events))
	}
}

func TestManagementStatusDisabledFileCredentialsAndMetadata(t *testing.T) {
	prevModels := fetchHostAuthModels
	prevFiles := fetchHostAuthFiles
	defer func() {
		fetchHostAuthModels = prevModels
		fetchHostAuthFiles = prevFiles
	}()

	// Host omits disabled OAuth file from auth.models, but keeps it in auth.list.
	fetchHostAuthModels = func() ([]pluginapi.HostAuthModels, error) {
		return []pluginapi.HostAuthModels{
			{ID: "claude:apikey:***", AuthIndex: "idx-api-active", Provider: "claude", Models: []string{"claude-sonnet-4-6"}},
		}, nil
	}
	fetchHostAuthFiles = func() ([]pluginapi.HostAuthFileEntry, error) {
		return []pluginapi.HostAuthFileEntry{
			{
				ID:          "claude-backup.json",
				AuthIndex:   "idx-oauth-disabled",
				Provider:    "claude",
				Name:        "/var/auth/claude-backup.json",
				Label:       "secret-file-label",
				Note:        "backup	account\nmax",
				BaseURL:     "https://u:pw@relay.example.com:8443/v1?token=secret",
				Status:      "disabled",
				Disabled:    true,
				Unavailable: true,
				Priority:    5,
				Source:      "file",
			},
		}, nil
	}

	// Pre-configure rule targeting the disabled OAuth credential; must NOT warn as orphaned.
	configureTest(t, "diagnostics: false\nrules:\n  - auth-indexes: [idx-api-active, idx-oauth-disabled]\n    models: ['*']\n")
	resp := callManagement(t, http.MethodGet, "/v0/management/plugins/relay-signature-compat/status")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status HTTP %d: %s", resp.StatusCode, resp.Body)
	}
	for _, secret := range []string{"secret-file-label", "u:pw", "token=secret", "/var/auth/"} {
		if bytes.Contains(resp.Body, []byte(secret)) {
			t.Fatalf("status response leaked %q: %s", secret, resp.Body)
		}
	}
	var payload statusResponse
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		t.Fatalf("decode statusResponse: %v", err)
	}
	if len(payload.Credentials) != 2 {
		t.Fatalf("expected 2 credentials (enabled + disabled file), got %+v", payload.Credentials)
	}
	if payload.Credentials[0].AuthIndex != "idx-api-active" || payload.Credentials[0].Disabled {
		t.Fatalf("expected active credential sorted first, got %+v", payload.Credentials[0])
	}
	dis := payload.Credentials[1]
	if dis.AuthIndex != "idx-oauth-disabled" || !dis.Disabled || dis.Status != "disabled" || dis.Name != "claude-backup.json" || dis.Label != "claude-backup.json" || dis.Note != "backup account max" || dis.BaseURL != "https://relay.example.com:8443" || dis.Priority != 5 || !dis.Unavailable {
		t.Fatalf("unexpected disabled OAuth metadata: %+v", dis)
	}
	for _, w := range payload.Warnings {
		if w.Code == "orphaned_auth_index" {
			t.Fatalf("disabled file credential must not trigger orphaned_auth_index: %+v", payload.Warnings)
		}
	}
}
