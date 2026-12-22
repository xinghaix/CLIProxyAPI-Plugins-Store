package app

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/store"
)

func TestOAuthCredentialEnrichmentAuthTypeIsolation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := &Runtime{store: st}
	r.SetAuthList(func() ([]pluginapi.HostAuthFileEntry, error) {
		return []pluginapi.HostAuthFileEntry{
			{AuthIndex: "oauth-index", ID: "oauth-id", Name: "shared.json", Provider: "codex", AccountType: "oauth2"},
			{AuthIndex: "api-index", ID: "api-id", Name: "shared.json", Provider: "codex", AccountType: "api_key"},
		}, nil
	})
	now := time.Now().UnixMilli()
	if _, err := st.InsertEvents(ctx, []store.Event{
		{Hash: "oauth", TimestampMS: now - 3000, Model: "test-model", AuthIndex: "oauth-index", AuthType: "oauth2", Provider: "codex", TotalTokens: 11},
		{Hash: "api-weak", TimestampMS: now - 2000, Model: "test-model", Source: "shared.json", AuthType: "api_key", Provider: "codex", TotalTokens: 23, Failed: true},
		{Hash: "api-conflicting-strong", TimestampMS: now - 1000, Model: "test-model", AuthIndex: "oauth-index", Source: "shared.json", AuthType: "api-key", Provider: "codex", TotalTokens: 99, Failed: true},
		{Hash: "unknown-weak", TimestampMS: now, Model: "test-model", Source: "shared.json", Provider: "codex", TotalTokens: 999, Failed: true},
	}); err != nil {
		t.Fatal(err)
	}
	run, err := st.StartInspection(ctx, "manual")
	if err != nil {
		t.Fatal(err)
	}
	for _, cache := range []store.InspectionResult{
		{AccountKey: "oauth", AuthIndex: "oauth-index", AuthID: "oauth-id", FileName: "shared.json", Provider: "codex", AuthType: "oauth2", PlanType: "oauth-plan", QuotaWindows: []string{"oauth-window"}},
		{AccountKey: "api-weak", FileName: "shared.json", Provider: "codex", AuthType: "api", PlanType: "api-plan", QuotaWindows: []string{"api-window"}},
		{AccountKey: "api-conflicting-strong", AuthIndex: "oauth-index", FileName: "shared.json", Provider: "codex", AuthType: "apikey", PlanType: "wrong-plan", QuotaWindows: []string{"wrong-window"}},
		{AccountKey: "unknown-weak", FileName: "shared.json", Provider: "codex", PlanType: "unknown-plan", QuotaWindows: []string{"unknown-window"}},
	} {
		cache.RunID = run.ID
		if _, err := st.InsertInspectionResult(ctx, cache); err != nil {
			t.Fatal(err)
		}
	}
	for _, includeAPIKeys := range []bool{false, true} {
		got, err := r.ListOAuthCredentials(ctx, includeAPIKeys)
		if err != nil {
			t.Fatal(err)
		}
		wantLen := 1
		if includeAPIKeys {
			wantLen = 2
		}
		if len(got) != wantLen {
			t.Fatalf("includeAPIKeys=%v: got %d credentials", includeAPIKeys, len(got))
		}
		for _, c := range got {
			wantTokens, wantPlan, wantWindow, wantStatus := int64(11), "oauth-plan", "oauth-window", "ok"
			if c.AuthType == "apikey" {
				wantTokens, wantPlan, wantWindow, wantStatus = 23, "api-plan", "api-window", "fail"
			}
			if c.History == nil || c.History.Requests != 1 || c.History.Tokens != wantTokens {
				t.Errorf("includeAPIKeys=%v %s history = %+v", includeAPIKeys, c.AuthType, c.History)
			}
			if c.PlanLabel != wantPlan || !reflect.DeepEqual(c.QuotaWindows, []any{wantWindow}) {
				t.Errorf("includeAPIKeys=%v %s cache = %q %#v", includeAPIKeys, c.AuthType, c.PlanLabel, c.QuotaWindows)
			}
			wantStatuses := make([]string, 8)
			wantStatuses[7] = wantStatus
			if !reflect.DeepEqual(c.RecentStatuses, wantStatuses) {
				t.Errorf("includeAPIKeys=%v %s statuses = %v", includeAPIKeys, c.AuthType, c.RecentStatuses)
			}
		}
	}
}

func TestEnrichAnalyticsDisplayMetadataAndBaseURLSanitization(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if got := store.SanitizeBaseURL("https://user:secret@api.deepseek.com:443/v1?key=abc#frag"); got != "https://api.deepseek.com:443/v1" {
		t.Fatalf("SanitizeBaseURL leaked or misformatted: %q", got)
	}
	if got := store.SanitizeBaseURL("http://10.18.4.22:8080/v1/"); got != "http://10.18.4.22:8080/v1" {
		t.Fatalf("SanitizeBaseURL ip:port = %q", got)
	}
	if got := store.SanitizeBaseURL("javascript:alert(1)"); got != "" {
		t.Fatalf("SanitizeBaseURL should reject non-http schemes, got %q", got)
	}

	r := &Runtime{store: st}
	r.SetAuthList(func() ([]pluginapi.HostAuthFileEntry, error) {
		return []pluginapi.HostAuthFileEntry{
			{
				AuthIndex:   "idx-ds",
				ID:          "id-ds",
				Name:        "openai-compat-0",
				Provider:    "openai-compatibility",
				Label:       "DeepSeek Official",
				BaseURL:     "https://api.deepseek.com/v1?api_key=secret",
				AccountType: "api_key",
			},
			{
				AuthIndex:   "idx-ollama",
				ID:          "id-ollama",
				Name:        "openai-compat-1",
				Provider:    "openai-compatibility",
				BaseURL:     "http://192.168.31.100:11434/v1",
				AccountType: "api_key",
			},
			{
				AuthIndex:   "idx-raw",
				ID:          "id-raw",
				Name:        "claude-api-key-0",
				Provider:    "claude",
				Label:       "sk-ant-secret-key-1234",
				AccountType: "api_key",
			},
		}, nil
	})

	now := time.Now().UnixMilli()
	if _, err := st.InsertEvents(ctx, []store.Event{
		{Hash: "ev-ds", TimestampMS: now - 3000, Model: "deepseek-reasoner", AuthIndex: "idx-ds", AuthType: "apikey", Provider: "openai-compatibility", Source: "sk-ds-1234", TotalTokens: 100},
		{Hash: "ev-ollama", TimestampMS: now - 2000, Model: "qwen2.5-coder", AuthIndex: "idx-ollama", AuthType: "apikey", Provider: "openai-compatibility", Source: "sk-ol-1234", BaseURL: "http://192.168.31.100:11434/v1", TotalTokens: 50},
		{Hash: "ev-raw", TimestampMS: now - 1000, Model: "claude-sonnet-4-6", AuthIndex: "idx-raw", AuthType: "apikey", Provider: "claude", Source: "sk-ant-9999", TotalTokens: 60},
		{Hash: "ev-custom-deleted", TimestampMS: now, Model: "qwen3-235b", AuthIndex: "idx-gone", AuthType: "apikey", Provider: "openrouter", Source: "sk-or-5555", BaseURL: "https://openrouter.ai/api/v1", TotalTokens: 80},
	}); err != nil {
		t.Fatal(err)
	}

	analytics, err := st.Analytics(ctx, store.AnalyticsRequest{
		FromMS:        now - 10_000,
		ToMS:          now + 10_000,
		Limit:         20,
		IncludeFailed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.EnrichAnalyticsDisplayMetadata(analytics)

	eventsObj := analytics["events"].(map[string]any)
	items := eventsObj["items"].([]map[string]any)
	byIdx := map[string]map[string]any{}
	for _, item := range items {
		byIdx[item["auth_index"].(string)] = item
	}
	if got := byIdx["idx-ds"]["provider_name"]; got != "DeepSeek Official" {
		t.Fatalf("idx-ds provider_name = %#v, want DeepSeek Official", got)
	}
	if got := byIdx["idx-ds"]["base_url"]; got != "https://api.deepseek.com/v1" {
		t.Fatalf("idx-ds base_url = %#v", got)
	}
	if got, _ := byIdx["idx-ollama"]["provider_name"].(string); got != "" {
		t.Fatalf("idx-ollama provider_name = %q, want empty", got)
	}
	if got := byIdx["idx-ollama"]["base_url"]; got != "http://192.168.31.100:11434/v1" {
		t.Fatalf("idx-ollama base_url = %#v", got)
	}
	if got, _ := byIdx["idx-raw"]["provider_name"].(string); got != "" {
		t.Fatalf("idx-raw should NOT promote sk- secret label or generic builtin provider, got %q", got)
	}
	if got := byIdx["idx-gone"]["provider_name"]; got != "openrouter" {
		t.Fatalf("idx-gone custom provider fallback = %#v, want openrouter", got)
	}

	acctRows := analytics["account_api_key_stats"].([]map[string]any)
	acctByIdx := map[string]map[string]any{}
	for _, row := range acctRows {
		acctByIdx[row["auth_index"].(string)] = row
	}
	if acctByIdx["idx-ds"]["provider_name"] != "DeepSeek Official" || acctByIdx["idx-ds"]["base_url"] != "https://api.deepseek.com/v1" {
		t.Fatalf("account_api_key_stats idx-ds = %#v", acctByIdx["idx-ds"])
	}
	if acctByIdx["idx-ollama"]["base_url"] != "http://192.168.31.100:11434/v1" {
		t.Fatalf("account_api_key_stats idx-ollama = %#v", acctByIdx["idx-ollama"])
	}
}

func TestBackfillHistoricalBaseURLAndSyntheticAPIKeyLabels(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	r := &Runtime{store: st}
	r.SetAuthList(func() ([]pluginapi.HostAuthFileEntry, error) {
		return []pluginapi.HostAuthFileEntry{
			{
				AuthIndex:   "idx-claude-synth",
				ID:          "claude:apikey:1",
				Name:        "claude:apikey:1",
				Provider:    "claude",
				Label:       "claude-apikey",
				AccountID:   "AnyRouter-Claude",
				BaseURL:     "https://anyrouter.top",
				AccountType: "api_key",
			},
		}, nil
	})

	now := time.Now().UnixMilli()
	if _, err := st.InsertEvents(ctx, []store.Event{
		// Historical event recorded before base_url/account_id existed (and empty auth_type).
		{Hash: "ev-old", TimestampMS: now - 120_000, Model: "gemini-4-neon", AuthIndex: "idx-hist", Provider: "claude", Source: "sk-BdP000000000000000000uAB1", TotalTokens: 100},
		// Newer event for the exact same credential carrying BaseURL and AccountID.
		{Hash: "ev-new", TimestampMS: now - 10_000, Model: "gemini-4-neon", AuthIndex: "idx-hist", Provider: "claude", Source: "sk-BdP000000000000000000uAB1", BaseURL: "https://anyrouter.top", AccountID: "AnyRouter", TotalTokens: 120},
		// OpenAI-compatible event with openai-compatible- prefix and empty auth_type, absent from host.auth.list.
		{Hash: "ev-compat", TimestampMS: now - 5_000, Model: "deepseek-r1", AuthIndex: "idx-compat-missing", Provider: "openai-compatible-deepseek", Source: "sk-ds-9999", BaseURL: "https://api.deepseek.com/v1", TotalTokens: 80},
		// Event matched to host.auth.list whose synthetic label is "claude-apikey".
		{Hash: "ev-synth", TimestampMS: now, Model: "claude-sonnet-4-6", AuthIndex: "idx-claude-synth", AuthType: "apikey", Provider: "claude", Source: "sk-ant-synth", TotalTokens: 90},
	}); err != nil {
		t.Fatal(err)
	}

	analytics, err := st.Analytics(ctx, store.AnalyticsRequest{
		FromMS:        now - 200_000,
		ToMS:          now + 10_000,
		Limit:         20,
		IncludeFailed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.EnrichAnalyticsDisplayMetadata(analytics)

	items := analytics["events"].(map[string]any)["items"].([]map[string]any)
	byHash := map[string]map[string]any{}
	for _, item := range items {
		byHash[item["event_hash"].(string)] = item
	}
	if byHash["ev-old"]["base_url"] != "https://anyrouter.top" {
		t.Fatalf("historical ev-old should inherit base_url from ev-new, got %#v", byHash["ev-old"]["base_url"])
	}
	if byHash["ev-old"]["provider_name"] != "AnyRouter" {
		t.Fatalf("historical ev-old should inherit account_id -> provider_name, got %#v", byHash["ev-old"]["provider_name"])
	}
	if byHash["ev-compat"]["provider_name"] != "deepseek" {
		t.Fatalf("ev-compat should strip openai-compatible- prefix, got %#v", byHash["ev-compat"]["provider_name"])
	}
	if byHash["ev-synth"]["provider_name"] != "AnyRouter-Claude" {
		t.Fatalf("ev-synth should skip synthetic 'claude-apikey' label and use AccountID, got %#v", byHash["ev-synth"]["provider_name"])
	}
}
