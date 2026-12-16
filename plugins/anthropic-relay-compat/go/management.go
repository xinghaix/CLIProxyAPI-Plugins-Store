package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

//go:embed assets/management.html
var managementPage []byte

var managementPageCSP = buildManagementCSP(managementPage)

func buildManagementCSP(html []byte) string {
	scriptSrc := "'none'"
	if start := bytes.Index(html, []byte("<script>")); start >= 0 {
		rest := html[start+len("<script>"):]
		if end := bytes.Index(rest, []byte("</script>")); end >= 0 {
			sum := sha256.Sum256(rest[:end])
			scriptSrc = "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		}
	}
	return "default-src 'none'; connect-src 'self'; img-src 'self' data:; style-src 'unsafe-inline'; script-src " + scriptSrc + "; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"
}

const (
	pluginLogoURL           = "https://cdn.jsdelivr.net/gh/xinghaix/CLIProxyAPI-Plugins-Store@main/plugins/anthropic-relay-compat/assets/logo.svg"
	managementStatusRel     = "/plugins/anthropic-relay-compat/status"
	managementStatusAbs     = "/v0/management/plugins/anthropic-relay-compat/status"
	managementCacheClearRel = "/plugins/anthropic-relay-compat/cache/clear"
	managementCacheClearAbs = "/v0/management/plugins/anthropic-relay-compat/cache/clear"
	managementDiagResetRel  = "/plugins/anthropic-relay-compat/diagnostics/reset"
	managementDiagResetAbs  = "/v0/management/plugins/anthropic-relay-compat/diagnostics/reset"
	resourceAppPath         = "/v0/resource/plugins/anthropic-relay-compat/app"
	contentTypeJSON         = "application/json; charset=utf-8"
	contentTypeHTML         = "text/html; charset=utf-8"
)

type managementRegistrationResponse struct {
	Routes    []pluginapi.ManagementRoute `json:"routes,omitempty"`
	Resources []pluginapi.ResourceRoute   `json:"resources,omitempty"`
}

type managementRequest struct {
	Method  string      `json:"Method"`
	Path    string      `json:"Path"`
	Headers http.Header `json:"Headers,omitempty"`
	Query   url.Values  `json:"Query,omitempty"`
	Body    []byte      `json:"Body,omitempty"`
}

type managementResponse struct {
	StatusCode int         `json:"StatusCode"`
	Headers    http.Header `json:"Headers"`
	Body       []byte      `json:"Body"`
}

type configView struct {
	Diagnostics    bool   `json:"diagnostics"`
	CaptureTimeout string `json:"capture_timeout"`
	CacheTTL       string `json:"cache_ttl"`
	MaxResponseKiB int    `json:"max_response_kib"`
	LegacyMode     bool   `json:"legacy_mode"`
	Rules          []rule `json:"rules"`
}

type runtimeView struct {
	ActiveCount       int     `json:"active_count"`
	ActiveCap         int     `json:"active_cap"`
	ActiveTranslated  int32   `json:"active_translated"`
	ActiveDirect      int32   `json:"active_direct"`
	ActiveBytes       int     `json:"active_bytes"`
	ActiveBudgetBytes int     `json:"active_budget_bytes"`
	SavedCount        int     `json:"saved_count"`
	SavedCap          int     `json:"saved_cap"`
	SavedBytes        int     `json:"saved_bytes"`
	SavedBudgetBytes  int     `json:"saved_budget_bytes"`
	HitRate           float64 `json:"hit_rate"`
}

type credentialView struct {
	AuthIndex string   `json:"auth_index"`
	Kind      string   `json:"kind"`
	Provider  string   `json:"provider"`
	Label     string   `json:"label,omitempty"`
	Email     string   `json:"email,omitempty"`
	BaseURL   string   `json:"base_url,omitempty"`
	Status    string   `json:"status,omitempty"`
	Disabled  bool     `json:"disabled,omitempty"`
	Models    []string `json:"models"`
}

type statusWarning struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

type statusResponse struct {
	Version          string            `json:"version"`
	StartedAt        string            `json:"started_at"`
	ReconfiguredAt   string            `json:"reconfigured_at"`
	Config           configView        `json:"config"`
	Runtime          runtimeView       `json:"runtime"`
	Counters         map[string]uint64 `json:"counters"`
	Events           []diagEvent       `json:"events"`
	EventsTotal      int               `json:"events_total"`
	EventsPage       int               `json:"events_page"`
	EventsPageSize   int               `json:"events_page_size"`
	EventsTotalPages int               `json:"events_total_pages"`
	Credentials      []credentialView  `json:"credentials"`
	Warnings         []statusWarning   `json:"warnings"`
}

// Mockable host callback hooks for unit testing.
var (
	fetchHostAuthModels = callHostAuthModels
	fetchHostAuthFiles  = callHostAuthFiles
)

func managementRegistration() managementRegistrationResponse {
	return managementRegistrationResponse{
		Routes: []pluginapi.ManagementRoute{
			{Method: http.MethodGet, Path: managementStatusRel},
			{Method: http.MethodPost, Path: managementCacheClearRel},
			{Method: http.MethodPost, Path: managementDiagResetRel},
		},
		Resources: []pluginapi.ResourceRoute{{
			Path:        "/app",
			Menu:        "Anthropic Relay Compat",
			Description: "Anthropic 签名回放运行状态、规则配置与实时诊断",
		}},
	}
}

func handleManagement(raw []byte) ([]byte, error) {
	var req managementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	rawPath := strings.TrimSpace(req.Path)
	query := url.Values{}
	if qIdx := strings.IndexByte(rawPath, '?'); qIdx >= 0 {
		if parsed, _ := url.ParseQuery(rawPath[qIdx+1:]); parsed != nil {
			for k, vs := range parsed {
				query[k] = append([]string(nil), vs...)
			}
		}
		rawPath = rawPath[:qIdx]
	}
	for k, vs := range req.Query {
		query[k] = append([]string(nil), vs...)
	}
	reqPath := path.Clean("/" + rawPath)
	if strings.EqualFold(req.Method, http.MethodGet) && (reqPath == resourceAppPath || strings.HasPrefix(reqPath, "/v0/resource/plugins/anthropic-relay-compat/app")) {
		return okEnvelope(managementPageResponse())
	}
	if strings.EqualFold(req.Method, http.MethodGet) && (reqPath == managementStatusRel || reqPath == managementStatusAbs) {
		return okEnvelope(jsonMgmtResponse(http.StatusOK, buildStatus(query)))
	}
	if strings.EqualFold(req.Method, http.MethodPost) && (reqPath == managementCacheClearRel || reqPath == managementCacheClearAbs) {
		mu.Lock()
		cleared := len(saved)
		cacheGen++
		saved = map[digest]entry{}
		byTurn = map[digest]turnSlot{}
		scopeBlockedUntil = map[digest]time.Time{}
		globalFallbackBlockedUntil = time.Time{}
		savedBytes = 0
		mu.Unlock()
		return okEnvelope(jsonMgmtResponse(http.StatusOK, map[string]any{"status": "ok", "cleared": cleared}))
	}
	if strings.EqualFold(req.Method, http.MethodPost) && (reqPath == managementDiagResetRel || reqPath == managementDiagResetAbs) {
		mu.Lock()
		eventCounts = map[string]uint64{}
		recentEvents = make([]diagEvent, recentEventsCap)
		recentCursor = 0
		recentFull = false
		mu.Unlock()
		return okEnvelope(jsonMgmtResponse(http.StatusOK, map[string]any{"status": "ok"}))
	}
	return okEnvelope(jsonMgmtResponse(http.StatusNotFound, map[string]any{"error": "route_not_found", "path": reqPath}))
}

func managementPageResponse() managementResponse {
	return managementResponse{
		StatusCode: http.StatusOK,
		Headers: http.Header{
			"Cache-Control":           []string{"no-store, no-cache, must-revalidate"},
			"Content-Security-Policy": []string{managementPageCSP},
			"Content-Type":            []string{contentTypeHTML},
			"X-Content-Type-Options":  []string{"nosniff"},
			"Referrer-Policy":         []string{"no-referrer"},
		},
		Body: append([]byte(nil), managementPage...),
	}
}

func jsonMgmtResponse(status int, payload any) managementResponse {
	raw, err := json.Marshal(payload)
	if err != nil {
		return managementResponse{
			StatusCode: http.StatusInternalServerError,
			Headers:    http.Header{"Content-Type": []string{contentTypeJSON}},
			Body:       []byte(`{"error":"marshal_failed"}`),
		}
	}
	return managementResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{contentTypeJSON}, "Cache-Control": []string{"no-store"}},
		Body:       raw,
	}
}

func snapshotRecentEventsLocked() []diagEvent {
	var n int
	if recentFull {
		n = len(recentEvents)
	} else {
		n = recentCursor
	}
	if n == 0 {
		return []diagEvent{}
	}
	out := make([]diagEvent, 0, n)
	for i := 0; i < n; i++ {
		idx := (recentCursor - 1 - i + len(recentEvents)) % len(recentEvents)
		if recentEvents[idx].Event != "" {
			out = append(out, recentEvents[idx])
		}
	}
	return out
}

func diagEventCategory(ev string) string {
	switch ev {
	case "cache_hit", "cache_hit_turn", "restored", "cache_miss", "cache_miss_empty", "result_mismatch":
		return "replay"
	case "captured", "translation_pending", "translated", "cache_evicted", "cache_expired", "reconfigured", "reconfigure_noop":
		return "capture"
	case "cache_full", "inflight_limit", "ambiguous":
		return "issue"
	default:
		if strings.HasPrefix(ev, "capture_") {
			return "issue"
		}
		return "skip"
	}
}

func paginateEvents(all []diagEvent, query url.Values) (pageItems []diagEvent, total, page, pageSize, totalPages int) {
	cat := strings.ToLower(strings.TrimSpace(query.Get("events_category")))
	if cat == "" {
		cat = "all"
	}
	q := strings.ToLower(strings.TrimSpace(query.Get("events_q")))

	filtered := all
	if cat != "all" || q != "" {
		filtered = make([]diagEvent, 0, len(all))
		for _, e := range all {
			if cat != "all" && diagEventCategory(e.Event) != cat {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(e.RequestHash), q) && !strings.Contains(strings.ToLower(e.Event), q) {
				continue
			}
			filtered = append(filtered, e)
		}
	}
	total = len(filtered)
	rawSize := strings.TrimSpace(query.Get("events_page_size"))
	if rawSize == "" {
		if total == 0 {
			return []diagEvent{}, 0, 1, recentEventsCap, 1
		}
		return filtered, total, 1, total, 1
	}
	parsedSize, err := strconv.Atoi(rawSize)
	if err != nil || parsedSize <= 0 {
		parsedSize = 20
	}
	if parsedSize > recentEventsCap {
		parsedSize = recentEventsCap
	}
	pageSize = parsedSize
	totalPages = (total + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	page = 1
	if rawPage := strings.TrimSpace(query.Get("events_page")); rawPage != "" {
		if p, err := strconv.Atoi(rawPage); err == nil && p > 0 {
			page = p
		}
	}
	if page > totalPages {
		page = totalPages
	}
	start := (page - 1) * pageSize
	if start >= total {
		return []diagEvent{}, total, page, pageSize, totalPages
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return filtered[start:end], total, page, pageSize, totalPages
}

func buildStatus(query url.Values) statusResponse {
	now := time.Now()
	mu.Lock()
	sweepExpiredLocked("status-sweep", now)
	cfgSnap := cloneConfig(currentCfg)
	limSnap := limit
	startSnap := startedAt
	reconfSnap := reconfigAt
	activeCnt := len(active)
	activeTransSnap := activeTranslated.Load()
	activeDirectSnap := activeDirectStream.Load() + activeDirectNonStream.Load()
	activeBufBytes := activeRetainedBytesLocked(nil)
	savedCnt := len(saved)
	savedBufBytes := savedBytes
	counts := make(map[string]uint64, len(eventCounts))
	for k, v := range eventCounts {
		counts[k] = v
	}
	allEvents := snapshotRecentEventsLocked()
	mu.Unlock()

	events, eventsTotal, eventsPage, eventsPageSize, eventsTotalPages := paginateEvents(allEvents, query)

	rulesOut := cfgSnap.Rules
	if rulesOut == nil {
		rulesOut = []rule{}
	}
	hits := counts["cache_hit"] + counts["cache_hit_turn"]
	misses := counts["cache_miss"] + counts["cache_miss_empty"]
	hitRate := 0.0
	if hits+misses > 0 {
		hitRate = float64(hits) / float64(hits+misses)
	}

	resp := statusResponse{
		Version:        pluginVersion,
		StartedAt:      startSnap.Format(time.RFC3339),
		ReconfiguredAt: reconfSnap.Format(time.RFC3339),
		Config: configView{
			Diagnostics:    cfgSnap.Diagnostics,
			CaptureTimeout: formatDuration(limSnap.Timeout),
			CacheTTL:       formatDuration(limSnap.TTL),
			MaxResponseKiB: int(limSnap.KiB),
			LegacyMode:     cfgSnap.legacy,
			Rules:          rulesOut,
		},
		Runtime: runtimeView{
			ActiveCount:       activeCnt,
			ActiveCap:         maxActiveAttempts,
			ActiveTranslated:  activeTransSnap,
			ActiveDirect:      activeDirectSnap,
			ActiveBytes:       activeBufBytes,
			ActiveBudgetBytes: retainedBudget,
			SavedCount:        savedCnt,
			SavedCap:          maxSavedEntries,
			SavedBytes:        savedBufBytes,
			SavedBudgetBytes:  retainedBudget,
			HitRate:           hitRate,
		},
		Counters:         counts,
		Events:           events,
		EventsTotal:      eventsTotal,
		EventsPage:       eventsPage,
		EventsPageSize:   eventsPageSize,
		EventsTotalPages: eventsTotalPages,
		Credentials:      []credentialView{},
		Warnings:         []statusWarning{},
	}

	if len(rulesOut) == 0 {
		resp.Warnings = append(resp.Warnings, statusWarning{Code: "empty_rules", Detail: "No active rules configured"})
	}
	if cfgSnap.legacy {
		resp.Warnings = append(resp.Warnings, statusWarning{Code: "legacy_config", Detail: "Using legacy auth-index/model configuration"})
	}

	configuredIdx := map[string]bool{}
	for _, r := range rulesOut {
		for _, idx := range r.Indexes {
			configuredIdx[idx] = true
		}
	}

	// Query host credential metadata outside mu (never returns plaintext secrets).
	authModels, errModels := fetchHostAuthModels()
	authFiles, _ := fetchHostAuthFiles()
	if errModels != nil {
		return resp
	}

	fileByIdx := map[string]pluginapi.HostAuthFileEntry{}
	for _, f := range authFiles {
		if idx := strings.TrimSpace(f.AuthIndex); idx != "" {
			fileByIdx[idx] = f
		}
	}

	foundIdx := map[string]string{}
	creds := make([]credentialView, 0, len(authModels))
	for _, m := range authModels {
		idx := strings.TrimSpace(m.AuthIndex)
		if idx == "" {
			continue
		}
		prov := strings.TrimSpace(m.Provider)
		foundIdx[idx] = prov
		isClaude := strings.EqualFold(prov, "claude")
		if !isClaude && !configuredIdx[idx] {
			continue
		}
		f, hasFile := fileByIdx[idx]
		kind := "api_key"
		if hasFile && f.AccountType != "api_key" {
			kind = "oauth"
		} else if !strings.Contains(m.ID, ":apikey:") && !strings.HasPrefix(m.ID, "claude:apikey") && hasFile {
			kind = "oauth"
		}
		shortIdx := idx
		if len(shortIdx) > 8 {
			shortIdx = shortIdx[:8]
		}
		email := ""
		if kind == "oauth" {
			email = strings.TrimSpace(f.Email)
		}
		// Never expose raw credential IDs or arbitrary file labels that could contain secrets.
		label := fmt.Sprintf("%s %s (%s)", prov, kindLabel(kind), shortIdx)
		if email != "" {
			label = email
		}
		models := append([]string(nil), m.Models...)
		sort.Strings(models)
		if models == nil {
			models = []string{}
		}
		status := strings.TrimSpace(f.Status)
		if status == "" {
			status = "active"
		}
		creds = append(creds, credentialView{
			AuthIndex: idx,
			Kind:      kind,
			Provider:  prov,
			Label:     label,
			Email:     email,
			BaseURL:   sanitizeBaseURL(f.BaseURL),
			Status:    status,
			Disabled:  f.Disabled,
			Models:    models,
		})
	}
	sort.Slice(creds, func(i, j int) bool {
		if creds[i].Kind != creds[j].Kind {
			return creds[i].Kind < creds[j].Kind
		}
		if creds[i].Label != creds[j].Label {
			return creds[i].Label < creds[j].Label
		}
		return creds[i].AuthIndex < creds[j].AuthIndex
	})
	resp.Credentials = creds

	var orphaned, nonClaude []string
	for idx := range configuredIdx {
		prov, exists := foundIdx[idx]
		if !exists {
			orphaned = append(orphaned, idx)
		} else if !strings.EqualFold(prov, "claude") {
			nonClaude = append(nonClaude, idx+" ("+prov+")")
		}
	}
	sort.Strings(orphaned)
	sort.Strings(nonClaude)
	if len(orphaned) > 0 {
		resp.Warnings = append(resp.Warnings, statusWarning{
			Code:   "orphaned_auth_index",
			Detail: strings.Join(orphaned, ", "),
		})
	}
	if len(nonClaude) > 0 {
		resp.Warnings = append(resp.Warnings, statusWarning{
			Code:   "non_claude_auth_index",
			Detail: strings.Join(nonClaude, ", "),
		})
	}
	return resp
}

func kindLabel(kind string) string {
	if kind == "oauth" {
		return "OAuth"
	}
	return "API Key"
}

// sanitizeBaseURL strips credentials, query strings, and fragments so URLs
// exposed to the management UI never leak tokens or userinfo.
func sanitizeBaseURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	return scheme + "://" + u.Host
}

func formatDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

func callHostAuthModels() ([]pluginapi.HostAuthModels, error) {
	raw, err := callHost(pluginabi.MethodHostAuthModels, map[string]any{})
	if err != nil {
		return nil, err
	}
	var resp pluginapi.HostAuthModelsResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode host.auth.models: %w", err)
	}
	return resp.Credentials, nil
}

func callHostAuthFiles() ([]pluginapi.HostAuthFileEntry, error) {
	raw, err := callHost(pluginabi.MethodHostAuthList, map[string]any{})
	if err != nil {
		return nil, err
	}
	var wrapped struct {
		Files []pluginapi.HostAuthFileEntry `json:"files"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Files != nil {
		return wrapped.Files, nil
	}
	var direct []pluginapi.HostAuthFileEntry
	if err := json.Unmarshal(raw, &direct); err == nil {
		return direct, nil
	}
	return nil, fmt.Errorf("decode host.auth.list: unsupported payload")
}
