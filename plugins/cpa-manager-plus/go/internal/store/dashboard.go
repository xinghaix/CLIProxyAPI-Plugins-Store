package store

import (
	"context"
	"sort"
	"time"
)

func (s *Store) Dashboard(ctx context.Context, todayStartMS, nowMS int64) (map[string]any, error) {
	return s.DashboardWithTimeZone(ctx, todayStartMS, nowMS, "")
}

func (s *Store) DashboardWithTimeZone(ctx context.Context, todayStartMS, nowMS int64, timeZone string) (map[string]any, error) {
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	if todayStartMS <= 0 || todayStartMS >= nowMS {
		todayStartMS = nowMS - 24*60*60*1000
	}
	analyticsReq := AnalyticsRequest{
		FromMS:        todayStartMS,
		ToMS:          nowMS,
		IncludeFailed: true,
		Limit:         5,
		Granularity:   "hour",
		TimeZone:      timeZone,
	}
	if timeZone != "" {
		analyticsReq.Location = ResolveAnalyticsLocation(timeZone)
	}
	analytics, err := s.Analytics(ctx, analyticsReq)
	if err != nil {
		return nil, err
	}
	rolling30m, err := s.rolling(ctx, nowMS)
	if err != nil {
		return nil, err
	}
	today := analytics["summary"]
	allModels, _ := analytics["model_stats"].([]map[string]any)
	topModels := append([]map[string]any(nil), allModels...)
	sort.Slice(topModels, func(i, j int) bool {
		leftCalls, _ := topModels[i]["calls"].(int64)
		rightCalls, _ := topModels[j]["calls"].(int64)
		if leftCalls != rightCalls {
			return leftCalls > rightCalls
		}
		leftCost, _ := topModels[i]["cost"].(float64)
		rightCost, _ := topModels[j]["cost"].(float64)
		return leftCost > rightCost
	})
	if len(topModels) > 5 {
		topModels = topModels[:5]
	}
	costModels := append([]map[string]any(nil), allModels...)
	sort.Slice(costModels, func(i, j int) bool {
		leftCost, _ := costModels[i]["cost"].(float64)
		rightCost, _ := costModels[j]["cost"].(float64)
		if leftCost != rightCost {
			return leftCost > rightCost
		}
		leftCalls, _ := costModels[i]["calls"].(int64)
		rightCalls, _ := costModels[j]["calls"].(int64)
		return leftCalls > rightCalls
	})
	if len(costModels) > 5 {
		costModels = costModels[:5]
	}
	providerRows, _ := analytics["provider_stats"].([]map[string]any)
	channelHealth := make([]map[string]any, 0, len(providerRows))
	for _, p := range providerRows {
		name, _ := p["provider"].(string)
		if name == "" {
			continue
		}
		channelHealth = append(channelHealth, map[string]any{
			"channel":      name,
			"provider":     name,
			"calls":        p["calls"],
			"success_rate": p["success_rate"],
			"failure_calls": p["failure_calls"],
		})
	}
	failures, _ := analytics["recent_failures"].([]map[string]any)
	return map[string]any{
		"today":            today,
		"rolling_30m":      rolling30m,
		"traffic_timeline": analytics["timeline"],
		"top_models_today": topModels,
		"model_cost_rank":  costModels,
		"recent_failures":  failures,
		"channel_health":   channelHealth,
		"token_mix":        []any{},
		"config_summary":   map[string]any{},
	}, nil
}

func (s *Store) rolling(ctx context.Context, nowMS int64) (map[string]any, error) {
	var calls, tokens int64
	err := s.db.QueryRowContext(ctx, `select count(*), coalesce(sum(total_tokens),0) from usage_events where timestamp_ms >= ? and timestamp_ms <= ?`, nowMS-30*60*1000, nowMS).Scan(&calls, &tokens)
	if err != nil {
		return nil, err
	}
	return map[string]any{"rpm": float64(calls) / 30, "tpm": float64(tokens) / 30, "total_calls": calls, "total_tokens": tokens}, nil
}
