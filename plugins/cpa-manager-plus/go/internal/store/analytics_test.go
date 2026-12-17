package store

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

func TestClampEventLimitAllowsThreeThousandWindow(t *testing.T) {
	if got := clampEventLimit(3_000); got != 3_000 {
		t.Fatalf("max window = %d, want 3000", got)
	}
	if got := clampEventLimit(1); got != 1 {
		t.Fatalf("min window = %d, want 1", got)
	}
	if got := clampEventLimit(0); got != 3_000 {
		t.Fatalf("empty limit = %d, want 3000", got)
	}
	if got := clampEventLimit(3_001); got != 3_000 {
		t.Fatalf("over max = %d, want 3000", got)
	}
}

func TestAnalyticsBackfillsProviderAcrossEventsForSameSource(t *testing.T) {
	rows := []Event{
		{Hash: "fixture-1", TimestampMS: 100, Model: "model", Source: "sk-custom-key", AuthType: "apikey", AuthIndex: "account-a", APIKeyHash: "key-1", TotalTokens: 10},
		{Hash: "fixture-2", TimestampMS: 200, Model: "model", Source: "sk-custom-key", AuthType: "apikey", AuthIndex: "account-a", APIKeyHash: "key-1", Provider: "openai-compatible-wzw.pp.ua", TotalTokens: 20},
	}

	ctx := context.Background()
	database := observationStore(t)
	if _, err := database.InsertEvents(ctx, rows); err != nil {
		t.Fatal(err)
	}
	result, err := database.Analytics(ctx, AnalyticsRequest{FromMS: 0, ToMS: 1000, IncludeFailed: true, Limit: 100, Granularity: "hour"})
	if err != nil {
		t.Fatal(err)
	}
	events := result["events"].(map[string]any)["items"].([]map[string]any)
	if len(events) != 2 || events[1]["provider"] != "openai-compatible-wzw.pp.ua" || events[1]["auth_provider_snapshot"] != "openai-compatible-wzw.pp.ua" {
		t.Fatalf("backfilled events = %#v", events)
	}
	accounts := result["account_api_key_stats"].([]map[string]any)
	if len(accounts) != 1 || accounts[0]["auth_provider_snapshot"] != "openai-compatible-wzw.pp.ua" {
		t.Fatalf("backfilled account summary = %#v", accounts)
	}
}

func TestAnalyticsProviderBackfillUsesAuthIdentityForSharedAPIKey(t *testing.T) {
	rows := []Event{
		{Hash: "fixture-1", TimestampMS: 100, Model: "model", Source: "sk-shared", AuthType: "apikey", AuthIndex: "auth-a", APIKeyHash: "key-shared", Provider: "openai-compatible-a.example", TotalTokens: 10},
		{Hash: "fixture-2", TimestampMS: 200, Model: "model", Source: "sk-shared", AuthType: "apikey", AuthIndex: "auth-b", APIKeyHash: "key-shared", Provider: "openai-compatible-b.example", TotalTokens: 20},
		{Hash: "fixture-3", TimestampMS: 300, Model: "model", Source: "sk-shared", AuthType: "apikey", AuthIndex: "auth-a", APIKeyHash: "key-shared", TotalTokens: 30},
		{Hash: "fixture-4", TimestampMS: 400, Model: "model", Source: "sk-shared", AuthType: "apikey", AuthIndex: "auth-b", APIKeyHash: "key-shared", TotalTokens: 40},
	}

	ctx := context.Background()
	database := observationStore(t)
	if _, err := database.InsertEvents(ctx, rows); err != nil {
		t.Fatal(err)
	}
	result, err := database.Analytics(ctx, AnalyticsRequest{FromMS: 0, ToMS: 1000, IncludeFailed: true, Limit: 100, Granularity: "hour"})
	if err != nil {
		t.Fatal(err)
	}
	events := result["events"].(map[string]any)["items"].([]map[string]any)
	if len(events) != 4 || events[1]["provider"] != "openai-compatible-a.example" || events[0]["provider"] != "openai-compatible-b.example" {
		t.Fatalf("shared API-key providers were mixed = %#v", events)
	}
}

func TestAnalyticsProviderBackfillLeavesProviderUnknownWhenIdentityIsAmbiguous(t *testing.T) {
	rows := []Event{
		{Hash: "fixture-1", TimestampMS: 100, Model: "model", Source: "sk-changing", AuthType: "apikey", AuthIndex: "auth-a", APIKeyHash: "key-changing", Provider: "openai-compatible-a.example", TotalTokens: 10},
		{Hash: "fixture-2", TimestampMS: 200, Model: "model", Source: "sk-changing", AuthType: "apikey", AuthIndex: "auth-a", APIKeyHash: "key-changing", Provider: "openai-compatible-b.example", TotalTokens: 20},
		{Hash: "fixture-3", TimestampMS: 300, Model: "model", Source: "sk-changing", AuthType: "apikey", AuthIndex: "auth-a", APIKeyHash: "key-changing", TotalTokens: 30},
	}

	ctx := context.Background()
	database := observationStore(t)
	if _, err := database.InsertEvents(ctx, rows); err != nil {
		t.Fatal(err)
	}
	result, err := database.Analytics(ctx, AnalyticsRequest{FromMS: 0, ToMS: 1000, IncludeFailed: true, Limit: 100, Granularity: "hour"})
	if err != nil {
		t.Fatal(err)
	}
	events := result["events"].(map[string]any)["items"].([]map[string]any)
	if len(events) != 3 || events[0]["provider"] != "" {
		t.Fatalf("ambiguous provider was invented = %#v", events)
	}
}

func TestAnalyticsProviderBackfillPrefersSourceSnapshot(t *testing.T) {
	rows := []Event{
		{Hash: "fixture-1", TimestampMS: 100, Model: "model", Source: "sk-custom-key", AuthType: "apikey", AuthIndex: "account-a", APIKeyHash: "key-1", Provider: "openai-compatible-old.example", TotalTokens: 10},
		{Hash: "fixture-2", TimestampMS: 200, Model: "model", Source: "sk-other-key", AuthType: "apikey", AuthIndex: "account-a", APIKeyHash: "key-1", Provider: "openai-compatible-new.example", TotalTokens: 20},
		{Hash: "fixture-3", TimestampMS: 300, Model: "model", Source: "sk-custom-key", AuthType: "apikey", AuthIndex: "account-a", APIKeyHash: "key-1", TotalTokens: 30},
	}

	ctx := context.Background()
	database := observationStore(t)
	if _, err := database.InsertEvents(ctx, rows); err != nil {
		t.Fatal(err)
	}
	result, err := database.Analytics(ctx, AnalyticsRequest{FromMS: 0, ToMS: 1000, IncludeFailed: true, Limit: 100, Granularity: "hour"})
	if err != nil {
		t.Fatal(err)
	}
	events := result["events"].(map[string]any)["items"].([]map[string]any)
	if len(events) != 3 || events[0]["provider"] != "openai-compatible-old.example" || events[2]["provider"] != "openai-compatible-old.example" {
		t.Fatalf("provider snapshots crossed or regressed = %#v", events)
	}
}

func TestAggregateAccountAPIKeyStatsByStableIdentity(t *testing.T) {
	rows := []eventRow{
		{ID: 1, TimestampMS: 100, Model: "model", Source: "oauth@example.com", AuthType: "oauth", AuthIndex: "account-a", APIKeyHash: "key-1", Provider: "openai", TotalTokens: 10},
		{ID: 2, TimestampMS: 200, Model: "model", Source: "oauth@example.com", AuthType: "oauth", AuthIndex: "account-b", APIKeyHash: "key-2", Provider: "xai", TotalTokens: 20},
		{ID: 3, TimestampMS: 300, Model: "model", Source: "sk-custom-key", AuthType: "apikey", AuthIndex: "account-a", APIKeyHash: "key-1", Provider: "openai", TotalTokens: 30},
	}

	result := aggregate(rows, nil, AnalyticsRequest{Limit: 100, Granularity: "hour"})
	combined := result["account_api_key_stats"].([]map[string]any)
	if len(combined) != 3 {
		t.Fatalf("account_api_key_stats count = %d, want 3", len(combined))
	}

	byIdentity := map[string]map[string]any{}
	for _, row := range combined {
		byIdentity[row["id"].(string)] = row
	}
	firstOAuth := byIdentity["auth-index::oauth::openai::account-a"]
	if firstOAuth["calls"] != int64(1) || firstOAuth["total_tokens"] != int64(10) || firstOAuth["auth_provider_snapshot"] != "openai" {
		t.Fatalf("first OAuth identity = %#v", firstOAuth)
	}
	secondOAuth := byIdentity["auth-index::oauth::xai::account-b"]
	if secondOAuth["calls"] != int64(1) || secondOAuth["total_tokens"] != int64(20) || secondOAuth["auth_provider_snapshot"] != "xai" {
		t.Fatalf("second OAuth identity = %#v", secondOAuth)
	}
	custom := byIdentity["auth-index::apikey::openai::account-a"]
	if custom["calls"] != int64(1) || custom["auth_type"] != "apikey" || custom["source"] != "sk-custom-key" {
		t.Fatalf("custom identity = %#v", custom)
	}
	if len(result["account_stats"].([]map[string]any)) != 2 || len(result["api_key_stats"].([]map[string]any)) != 2 {
		t.Fatalf("legacy dimensions must remain available: %#v", result)
	}
}

func TestAccountSnapshotUsesAuthIDAndMatchesFilters(t *testing.T) {
	row := eventRow{AuthID: "fallback-account", APIKeyHash: "key-1"}
	if accountSnapshot(row) != "fallback-account" {
		t.Fatalf("account snapshot = %q", accountSnapshot(row))
	}
	if !matches(row, AnalyticsRequest{Accounts: []string{"fallback-account"}, APIKeyHashes: []string{"key-1"}}) {
		t.Fatal("fallback account and API key filters must match")
	}

	empty := eventRow{}
	if accountSnapshot(empty) != "unknown" || apiKeySnapshot(empty) != "unknown" || sourceSnapshot(empty) != "unknown" {
		t.Fatalf("empty snapshots = %q / %q / %q", accountSnapshot(empty), apiKeySnapshot(empty), sourceSnapshot(empty))
	}
	result := aggregate([]eventRow{empty}, nil, AnalyticsRequest{Limit: 100, Granularity: "hour"})
	combined := result["account_api_key_stats"].([]map[string]any)
	if len(combined) != 1 || combined[0]["source"] != "unknown" {
		t.Fatalf("empty source row = %#v", combined)
	}
}

func TestEventJSONIncludesSourceAndAuthType(t *testing.T) {
	value := eventJSON(eventRow{AuthID: "fallback-account", Source: "oauth@example.com", AuthType: "oauth"}, Price{})
	if value["account_snapshot"] != "fallback-account" || value["source"] != "oauth@example.com" || value["auth_type"] != "oauth" {
		t.Fatalf("event JSON = %#v", value)
	}

	empty := eventJSON(eventRow{}, Price{})
	if empty["source"] != "unknown" {
		t.Fatalf("empty event source = %#v", empty["source"])
	}
}

func TestEventJSONIncludesModelAlias(t *testing.T) {
	mapped := eventJSON(eventRow{Model: "gpt-5", Alias: "g5"}, Price{})
	if mapped["model"] != "gpt-5" || mapped["alias"] != "g5" || mapped["requested_model"] != "g5" || mapped["resolved_model"] != "gpt-5" {
		t.Fatalf("mapped event JSON = %#v", mapped)
	}

	same := eventJSON(eventRow{Model: "gpt-5", Alias: "gpt-5"}, Price{})
	if same["alias"] != "gpt-5" || same["requested_model"] != "gpt-5" || same["resolved_model"] != "gpt-5" {
		t.Fatalf("unmapped event JSON = %#v", same)
	}

	legacy := eventJSON(eventRow{Model: "gpt-5"}, Price{})
	if legacy["alias"] != "" || legacy["requested_model"] != "gpt-5" || legacy["resolved_model"] != "gpt-5" {
		t.Fatalf("legacy event JSON = %#v", legacy)
	}
}

func TestIncludesModelMatchesAliasOrMappedName(t *testing.T) {
	row := eventRow{Model: "gpt-5", Alias: "g5"}
	if !includesModel([]string{"g5"}, row) || !includesModel([]string{"gpt-5"}, row) {
		t.Fatal("filter must match requested alias or mapped model")
	}
	if includesModel([]string{"other"}, row) {
		t.Fatal("unrelated model filter must not match")
	}
	if !includesModel(nil, row) {
		t.Fatal("empty model filter must match")
	}
}

func TestEventJSONIncludesRequestProtocol(t *testing.T) {
	websocket := eventJSON(eventRow{ExecutorType: "CodexWebsocketsExecutor"}, Price{})
	if websocket["executor_type"] != "CodexWebsocketsExecutor" || websocket["protocol"] != "websocket" {
		t.Fatalf("websocket event JSON = %#v", websocket)
	}

	xai := eventJSON(eventRow{ExecutorType: "XAIWebsocketsExecutor"}, Price{})
	if xai["protocol"] != "websocket" {
		t.Fatalf("xai websocket protocol = %#v", xai["protocol"])
	}

	httpRow := eventJSON(eventRow{ExecutorType: "OpenAICompatExecutor"}, Price{})
	if httpRow["executor_type"] != "OpenAICompatExecutor" || httpRow["protocol"] != "http" {
		t.Fatalf("http event JSON = %#v", httpRow)
	}

	empty := eventJSON(eventRow{}, Price{})
	if empty["executor_type"] != "" || empty["protocol"] != "http" {
		t.Fatalf("empty protocol = %#v / %#v", empty["executor_type"], empty["protocol"])
	}
}

func TestCacheHitRateIsExposedForEventsAndAggregates(t *testing.T) {
	rows := []eventRow{
		{ID: 1, TimestampMS: 100, Model: "gpt-test", InputTokens: 1_000, CachedTokens: 400, TotalTokens: 1_000},
		{ID: 2, TimestampMS: 200, Provider: "anthropic", Model: "gpt-test", InputTokens: 100, CacheReadTokens: 30, CacheCreationTokens: 20, TotalTokens: 150},
	}
	result := aggregate(rows, nil, AnalyticsRequest{Limit: 100, Granularity: "hour"})
	summary := result["summary"].(map[string]any)
	if summary["cache_hit_tokens"] != int64(430) || summary["cache_hit_input_tokens"] != int64(1_150) {
		t.Fatalf("cache totals = %#v", summary)
	}
	if rate := summary["cache_hit_rate"].(float64); rate < 0.3739 || rate > 0.3740 {
		t.Fatalf("summary cache hit rate = %v, want about %v", rate, 430.0/1150.0)
	}
	modelStats := result["model_stats"].([]map[string]any)
	if len(modelStats) != 1 || modelStats[0]["cache_hit_rate"] != summary["cache_hit_rate"] {
		t.Fatalf("model cache hit rate = %#v, summary = %#v", modelStats, summary)
	}
	events := result["events"].(map[string]any)["items"].([]map[string]any)
	if len(events) != 2 || events[0]["cache_hit_rate"] != 0.4 || events[1]["cache_hit_rate"] != 0.2 {
		t.Fatalf("event cache hit rate = %#v", events)
	}
}

func TestAggregateHeatmapBucketsByUTCWeekdayAndHour(t *testing.T) {
	sundayAfternoon := time.Date(2024, 1, 7, 15, 10, 0, 0, time.UTC).UnixMilli()
	mondayMorning := time.Date(2024, 1, 8, 9, 5, 0, 0, time.UTC).UnixMilli()
	result := aggregate([]eventRow{
		{ID: 1, TimestampMS: sundayAfternoon, Model: "a", TotalTokens: 10, Failed: 1},
		{ID: 2, TimestampMS: sundayAfternoon + 1000, Model: "a", TotalTokens: 20},
		{ID: 3, TimestampMS: mondayMorning, Model: "b", TotalTokens: 5},
	}, nil, AnalyticsRequest{Limit: 100, Granularity: "hour"})
	points := result["heatmap"].([]map[string]any)
	if len(points) != 2 {
		t.Fatalf("heatmap points = %d, want 2: %#v", len(points), points)
	}
	byKey := map[string]map[string]any{}
	for _, point := range points {
		byKey[fmt.Sprintf("%v-%v", point["weekday"], point["hour"])] = point
	}
	sunday := byKey["0-15"]
	if sunday == nil || sunday["calls"] != int64(2) {
		t.Fatalf("sunday afternoon = %#v", sunday)
	}
	if sunday["failure_rate"].(float64) < 0.49 || sunday["failure_rate"].(float64) > 0.51 {
		t.Fatalf("sunday failure rate = %#v", sunday["failure_rate"])
	}
	monday := byKey["1-9"]
	if monday == nil || monday["calls"] != int64(1) {
		t.Fatalf("monday morning = %#v", monday)
	}
}

func TestAnalyticsPersistsAndSearchesModelAlias(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.InsertEvents(ctx, []Event{
		{Hash: "alias-1", TimestampMS: 1_000, Model: "gpt-5", Alias: "g5", TotalTokens: 10},
		{Hash: "plain-1", TimestampMS: 2_000, Model: "claude-sonnet", TotalTokens: 4},
	}); err != nil {
		t.Fatal(err)
	}

	result, err := database.Analytics(ctx, AnalyticsRequest{FromMS: 0, ToMS: 3_000, Limit: 10, Search: "g5", IncludeFailed: true})
	if err != nil {
		t.Fatal(err)
	}
	events := result["events"].(map[string]any)["items"].([]map[string]any)
	if len(events) != 1 || events[0]["model"] != "gpt-5" || events[0]["alias"] != "g5" {
		t.Fatalf("search by alias = %#v", events)
	}

	filtered, err := database.Analytics(ctx, AnalyticsRequest{FromMS: 0, ToMS: 3_000, Limit: 10, Models: []string{"g5"}, IncludeFailed: true})
	if err != nil {
		t.Fatal(err)
	}
	filteredEvents := filtered["events"].(map[string]any)["items"].([]map[string]any)
	if len(filteredEvents) != 1 || filteredEvents[0]["alias"] != "g5" {
		t.Fatalf("filter by alias = %#v", filteredEvents)
	}
}

func TestAnalyticsProviderFilterUsesSourceSnapshotForMissingEvents(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.InsertEvents(ctx, []Event{
		{Hash: "provider-missing", TimestampMS: 1_000, Model: "model", Source: "sk-custom-key", AuthType: "apikey", Provider: "", TotalTokens: 10},
		{Hash: "provider-known", TimestampMS: 2_000, Model: "model", Source: "sk-custom-key", AuthType: "apikey", Provider: "openai-compatible-wzw.pp.ua", TotalTokens: 20},
	}); err != nil {
		t.Fatal(err)
	}

	result, err := database.Analytics(ctx, AnalyticsRequest{
		FromMS: 0, ToMS: 3_000, Limit: 10,
		Providers: []string{"openai-compatible-wzw.pp.ua"}, IncludeFailed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	events := result["events"].(map[string]any)["items"].([]map[string]any)
	if len(events) != 2 || events[0]["provider"] != "openai-compatible-wzw.pp.ua" || events[1]["provider"] != "openai-compatible-wzw.pp.ua" {
		t.Fatalf("provider-filtered events = %#v", events)
	}

	searched, err := database.Analytics(ctx, AnalyticsRequest{
		FromMS: 0, ToMS: 3_000, Limit: 10, Search: "wzw.pp.ua", IncludeFailed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	searchedEvents := searched["events"].(map[string]any)["items"].([]map[string]any)
	if len(searchedEvents) != 2 || searchedEvents[0]["provider"] != "openai-compatible-wzw.pp.ua" || searchedEvents[1]["provider"] != "openai-compatible-wzw.pp.ua" {
		t.Fatalf("provider-searched events = %#v", searchedEvents)
	}
}

func TestCacheHitRateClampsMalformedValues(t *testing.T) {
	if got := cacheHitRate(1_500, 1_000); got != 1 {
		t.Fatalf("cache hit rate = %v, want 1", got)
	}
	if got := cacheHitRate(1_500, 0); got != 0 {
		t.Fatalf("empty cache hit rate = %v, want 0", got)
	}
}

func TestMatchesAdvertisedFilters(t *testing.T) {
	row := eventRow{AuthID: "slow.json", AuthIndex: "slow-index", LatencyMS: sql.NullInt64{Int64: 1000, Valid: true}, CacheReadTokens: 7}
	cases := []struct {
		name    string
		request AnalyticsRequest
		row     eventRow
		want    bool
	}{
		{"auth filename", AnalyticsRequest{AuthFiles: []string{"slow.json"}}, row, true},
		{"UI account snapshot", AnalyticsRequest{AuthFiles: []string{"slow-index"}}, row, true},
		{"other auth", AnalyticsRequest{AuthFiles: []string{"fast.json"}}, row, false},
		{"latency equal", AnalyticsRequest{MinLatencyMS: 1000}, row, true},
		{"latency below threshold", AnalyticsRequest{MinLatencyMS: 1001}, row, false},
		{"latency null", AnalyticsRequest{MinLatencyMS: 1}, eventRow{LatencyMS: sql.NullInt64{Int64: 2000}}, false},
		{"read cache hit", AnalyticsRequest{CacheStatus: "hit"}, row, true},
		{"cached alias hit", AnalyticsRequest{CacheStatus: "hit"}, eventRow{CachedTokens: 7}, true},
		{"read is not miss", AnalyticsRequest{CacheStatus: "miss"}, row, false},
		{"creation is miss", AnalyticsRequest{CacheStatus: "miss"}, eventRow{CacheCreationTokens: 7}, true},
		{"creation is not hit", AnalyticsRequest{CacheStatus: "hit"}, eventRow{CacheCreationTokens: 7}, false},
		{"combined filters", AnalyticsRequest{AuthFiles: []string{"slow-index"}, MinLatencyMS: 1000, CacheStatus: "hit"}, row, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := matches(tc.row, tc.request); got != tc.want {
				t.Fatalf("matches=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestMatchesProducerCacheStatus(t *testing.T) {
	cases := []struct {
		name, provider, executor string
		cached, read, creation   int64
		hit                      bool
	}{
		{"claude creation alias", "claude", "", 7, 0, 7, false},
		{"anthropic creation alias", " ANTHROPIC ", "", 7, 0, 7, false},
		{"claude executor creation alias", "custom", "ClaudeExecutor", 7, 0, 7, false},
		{"anthropic executor creation alias", "custom", "AnthropicExecutor", 7, 0, 7, false},
		{"claude read", "claude", "", 7, 3, 7, true},
		{"OpenAI cached", "openai", "", 7, 0, 7, true},
		{"OpenAI read", "openai", "", 0, 3, 7, true},
		{"compat executor overrides Claude", "claude", "OpenAICompatExecutor", 7, 0, 7, true},
		{"compat provider overrides Claude executor", "openai-compatibility", "ClaudeExecutor", 7, 0, 7, true},
		{"compat prefix overrides Anthropic executor", "openai-compatible-test", "AnthropicExecutor", 7, 0, 7, true},
	}
	for _, tc := range cases {
		for _, status := range []string{"hit", "miss"} {
			t.Run(tc.name+"/"+status, func(t *testing.T) {
				row := eventRow{Provider: tc.provider, ExecutorType: tc.executor, CachedTokens: tc.cached, CacheReadTokens: tc.read, CacheCreationTokens: tc.creation}
				want := tc.hit == (status == "hit")
				if got := matches(row, AnalyticsRequest{CacheStatus: status}); got != want {
					t.Fatalf("matches(%s)=%v want=%v", status, got, want)
				}
			})
		}
	}
}

func TestAnalyticsFilterOptionsRetainAllWindowItemsWhenFiltered(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.InsertEvents(ctx, []Event{
		{Hash: "ev-gemini", TimestampMS: 1_000, Provider: "gemini", Model: "gemini-2.5-pro", AuthIndex: "idx-gem", Source: "gem@example.com", AuthType: "oauth", APIKeyHash: "key-gem", TotalTokens: 100},
		{Hash: "ev-codex", TimestampMS: 2_000, Provider: "codex", Model: "gpt-5", Alias: "g5-alias", AuthIndex: "idx-codex", Source: "codex@example.com", AuthType: "oauth", APIKeyHash: "key-codex", TotalTokens: 200, Failed: true, FailStatusCode: 429},
	}); err != nil {
		t.Fatal(err)
	}

	result, err := database.Analytics(ctx, AnalyticsRequest{
		FromMS:        0,
		ToMS:          5_000,
		Limit:         10,
		Providers:     []string{"GEMINI"},
		IncludeFailed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	events := result["events"].(map[string]any)["items"].([]map[string]any)
	if len(events) != 1 || events[0]["event_hash"] != "ev-gemini" {
		t.Fatalf("filtered events = %#v", events)
	}
	filterOpts := result["filter_options"].(map[string]any)
	providers := filterOpts["providers"].([]string)
	if len(providers) != 2 || providers[0] != "codex" || providers[1] != "gemini" {
		t.Fatalf("expected all window providers in filter_options, got %#v", providers)
	}
	accounts := filterOpts["accounts"].([]map[string]any)
	if len(accounts) != 2 {
		t.Fatalf("expected all window accounts in filter_options, got %#v", accounts)
	}
	apiKeys := filterOpts["api_keys"].([]map[string]any)
	if len(apiKeys) != 2 {
		t.Fatalf("expected all window api_keys in filter_options, got %#v", apiKeys)
	}
}

func TestEventJSONPopulatesMetadataAndDeduplicatesMirroredCacheTokens(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.InsertEvents(ctx, []Event{
		{
			Hash:                   "real-hash-1",
			TimestampMS:            1_000,
			Provider:               "codex",
			Model:                  "gpt-5",
			InputTokens:            1000,
			OutputTokens:           100,
			CachedTokens:           600,
			CacheReadTokens:        600,
			TotalTokens:            1100,
			LatencyMS:              250,
			TTFTMS:                 0,
			ResponseCorrelationKey: "corr-123",
			ResponseHeadersJSON:    `{"X-Trace-ID":["trace-abc"],"Retry-After":["30"]}`,
		},
	}); err != nil {
		t.Fatal(err)
	}

	result, err := database.Analytics(ctx, AnalyticsRequest{FromMS: 0, ToMS: 5_000, Limit: 10, IncludeFailed: true})
	if err != nil {
		t.Fatal(err)
	}
	summary := result["summary"].(map[string]any)
	if summary["cache_tokens"] != int64(600) || summary["cache_hit_tokens"] != int64(600) {
		t.Fatalf("expected deduplicated cache tokens 600, got summary=%#v", summary)
	}
	item := result["events"].(map[string]any)["items"].([]map[string]any)[0]
	if item["event_hash"] != "real-hash-1" || item["request_id"] != "corr-123" || item["header_trace_id"] != "trace-abc" {
		t.Fatalf("unexpected event metadata: %#v", item)
	}
	if item["ttft_ms"] != nil || item["fail_status_code"] != nil {
		t.Fatalf("zero ttft_ms and fail_status_code should be nil: %#v", item)
	}
}

func TestCacheHitRateHandlesClaudeCreationMissAndSubsetReadOnly(t *testing.T) {
	rows := []eventRow{
		// Claude cache-creation miss: CachedTokens aliases CacheCreationTokens with CacheReadTokens == 0.
		{ID: 1, TimestampMS: 100, Provider: "claude", Model: "claude-sonnet", InputTokens: 100, CachedTokens: 5000, CacheReadTokens: 0, CacheCreationTokens: 5000, TotalTokens: 5100},
		// OpenAI/Codex subset event with CacheReadTokens only.
		{ID: 2, TimestampMS: 200, Provider: "codex", Model: "gpt-5.4", InputTokens: 1000, CachedTokens: 0, CacheReadTokens: 800, TotalTokens: 1000},
		// Subset event with cache write included in InputTokens.
		{ID: 3, TimestampMS: 300, Provider: "openai", Model: "gpt-5.6-sol", InputTokens: 1000, CachedTokens: 200, CacheReadTokens: 200, CacheCreationTokens: 100, TotalTokens: 1000},
	}
	result := aggregate(rows, nil, AnalyticsRequest{Limit: 10, Granularity: "hour"})
	events := result["events"].(map[string]any)["items"].([]map[string]any)
	if events[0]["cache_hit_rate"] != 0.0 {
		t.Fatalf("claude cache-creation miss must be 0%%, got %#v", events[0]["cache_hit_rate"])
	}
	if events[1]["cache_hit_rate"] != 0.8 {
		t.Fatalf("subset read-only cache hit rate = %#v, want 0.8", events[1]["cache_hit_rate"])
	}
	if events[2]["cache_hit_rate"] != 0.2 {
		t.Fatalf("subset write+read cache hit rate = %#v, want 0.2", events[2]["cache_hit_rate"])
	}
}

func TestAnalyticsAvgCostLatencyRetryAfterAndChannelHealth(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.ReplacePrices(ctx, map[string]Price{
		"claude-sonnet-4-6": {Prompt: 3, Completion: 15},
	}); err != nil {
		t.Fatal(err)
	}
	nowMS := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC).UnixMilli()
	if _, err := database.InsertEvents(ctx, []Event{
		{
			Hash: "priced-1", TimestampMS: nowMS - 10_000, Provider: "claude", Model: "Claude-Sonnet-4-6",
			InputTokens: 1_000_000, OutputTokens: 0, TotalTokens: 1_000_000, LatencyMS: 2000,
			ResponseHeadersJSON: `{"Retry-After":["30"]}`,
		},
		{
			Hash: "unpriced-zero-lat", TimestampMS: nowMS - 5_000, Provider: "codex", Model: "unknown-unpriced",
			InputTokens: 0, OutputTokens: 0, TotalTokens: 0, LatencyMS: 0, Failed: true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	result, err := database.Analytics(ctx, AnalyticsRequest{FromMS: nowMS - 60_000, ToMS: nowMS, IncludeFailed: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	summary := result["summary"].(map[string]any)
	if summary["priced_calls"] != int64(1) || summary["unpriced_calls"] != int64(1) {
		t.Fatalf("unexpected priced counts: %#v", summary)
	}
	// Average cost per call must divide by PricedCalls (1 -> $3.00), not all Calls (2 -> $1.50).
	if summary["average_cost_per_call"] != 3.0 {
		t.Fatalf("average_cost_per_call = %#v, want 3.0", summary["average_cost_per_call"])
	}
	// Unmeasured 0ms latency must not pull average_latency_ms down to 1000ms.
	if summary["average_latency_ms"] != 2000.0 {
		t.Fatalf("average_latency_ms = %#v, want 2000.0", summary["average_latency_ms"])
	}
	if summary["zero_token_calls"] != int64(1) {
		t.Fatalf("zero_token_calls = %#v, want 1", summary["zero_token_calls"])
	}
	events := result["events"].(map[string]any)["items"].([]map[string]any)
	if events[0]["latency_ms"] != nil {
		t.Fatalf("zero latency_ms should serialize as nil, got %#v", events[0]["latency_ms"])
	}
	if events[1]["header_quota_recover_at_ms"] != (nowMS-10_000)+30_000 {
		t.Fatalf("relative Retry-After recover_at = %#v, want %d", events[1]["header_quota_recover_at_ms"], (nowMS-10_000)+30_000)
	}
	dash, err := database.Dashboard(ctx, nowMS-60_000, nowMS)
	if err != nil {
		t.Fatal(err)
	}
	channels, _ := dash["channel_health"].([]map[string]any)
	if len(channels) != 2 {
		t.Fatalf("expected 2 channel_health entries, got %#v", channels)
	}
}
