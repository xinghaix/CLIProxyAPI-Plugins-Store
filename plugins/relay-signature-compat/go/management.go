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
	pluginLogoURL           = "https://cdn.jsdelivr.net/gh/xinghaix/CLIProxyAPI-Plugins-Store@main/plugins/relay-signature-compat/assets/logo.svg"
	managementStatusRel     = "/plugins/relay-signature-compat/status"
	managementStatusAbs     = "/v0/management/plugins/relay-signature-compat/status"
	managementEventsWaitRel = "/plugins/relay-signature-compat/events/wait"
	managementEventsWaitAbs = "/v0/management/plugins/relay-signature-compat/events/wait"
	managementCacheClearRel = "/plugins/relay-signature-compat/cache/clear"
	managementCacheClearAbs = "/v0/management/plugins/relay-signature-compat/cache/clear"
	managementDiagResetRel  = "/plugins/relay-signature-compat/diagnostics/reset"
	managementDiagResetAbs  = "/v0/management/plugins/relay-signature-compat/diagnostics/reset"
	managementProvFlushRel  = "/plugins/relay-signature-compat/provenance/flush"
	managementProvFlushAbs  = "/v0/management/plugins/relay-signature-compat/provenance/flush"
	resourceAppPath         = "/v0/resource/plugins/relay-signature-compat/app"
	contentTypeJSON         = "application/json; charset=utf-8"
	contentTypeHTML         = "text/html; charset=utf-8"
)

type managementRegistrationResponse struct {
	Routes    []pluginapi.ManagementRoute `json:"routes,omitempty"`
	Resources []pluginapi.ResourceRoute   `json:"resources,omitempty"`
}

type managementRequest struct {
	Method         string      `json:"Method"`
	Path           string      `json:"Path"`
	Headers        http.Header `json:"Headers,omitempty"`
	Query          url.Values  `json:"Query,omitempty"`
	Body           []byte      `json:"Body,omitempty"`
	HostCallbackID string      `json:"host_callback_id,omitempty"`
}

type managementResponse struct {
	StatusCode int         `json:"StatusCode"`
	Headers    http.Header `json:"Headers"`
	Body       []byte      `json:"Body"`
}

type configView struct {
	Diagnostics             bool   `json:"diagnostics"`
	CrossProtocolFallback   string `json:"cross_protocol_fallback"`
	CaptureTimeout          string `json:"capture_timeout"`
	CacheTTL                string `json:"cache_ttl"`
	MaxResponseKiB          int    `json:"max_response_kib"`
	ProvenanceTTL           string `json:"provenance_ttl"`
	ProvenancePersistence   string `json:"provenance_persistence"`
	ProvenanceFile          string `json:"provenance_file"`
	ProvenanceFlushInterval string `json:"provenance_flush_interval"`
	LegacyMode              bool   `json:"legacy_mode"`
	Rules                   []rule `json:"rules"`
}

type runtimeView struct {
	ActiveCount             int     `json:"active_count"`
	ActiveCap               int     `json:"active_cap"`
	ActiveTranslated        int32   `json:"active_translated"`
	ActiveDirect            int32   `json:"active_direct"`
	ActiveBytes             int     `json:"active_bytes"`
	ActiveBudgetBytes       int     `json:"active_budget_bytes"`
	SavedCount              int     `json:"saved_count"`
	SavedCap                int     `json:"saved_cap"`
	SavedBytes              int     `json:"saved_bytes"`
	SavedBudgetBytes        int     `json:"saved_budget_bytes"`
	SigOwnerCount           int     `json:"sig_owner_count"`
	SigOwnerCap             int     `json:"sig_owner_cap"`
	RevokedSigCount         int     `json:"revoked_sig_count"`
	RevokedSigCap           int     `json:"revoked_sig_cap"`
	HitRate                 float64 `json:"hit_rate"`
	ProvenanceStoreEnabled  bool    `json:"provenance_store_enabled"`
	ProvenanceStorePath     string  `json:"provenance_store_path,omitempty"`
	ProvenanceDirty         bool    `json:"provenance_dirty"`
	ProvenanceFileBytes     int64   `json:"provenance_file_bytes"`
	ProvenanceLoadedCount   int     `json:"provenance_loaded_count"`
	ProvenanceLastLoadedAt  string  `json:"provenance_last_loaded_at,omitempty"`
	ProvenanceLastFlushedAt string  `json:"provenance_last_flushed_at,omitempty"`
	ProvenanceLastError     string  `json:"provenance_last_error,omitempty"`
}

type credentialView struct {
	AuthIndex   string   `json:"auth_index"`
	Provider    string   `json:"provider"`
	Kind        string   `json:"kind"` // "api_key" or "oauth"
	Label       string   `json:"label"`
	Name        string   `json:"name,omitempty"`
	Email       string   `json:"email,omitempty"`
	Note        string   `json:"note,omitempty"`
	BaseURL     string   `json:"base_url,omitempty"`
	Status      string   `json:"status,omitempty"`
	Disabled    bool     `json:"disabled,omitempty"`
	Unavailable bool     `json:"unavailable,omitempty"`
	Priority    int      `json:"priority,omitempty"`
	Models      []string `json:"models,omitempty"`
}

type statusWarning struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

type statusResponse struct {
	Version          string            `json:"version"`
	StartedAt        string            `json:"started_at"`
	ReconfiguredAt   string            `json:"reconfigured_at"`
	Revision         changeRevision    `json:"revision"`
	Config           configView        `json:"config"`
	Runtime          runtimeView       `json:"runtime"`
	Counters         map[string]uint64 `json:"counters"`
	Events           []diagEvent       `json:"events"`
	EventsTotal      int               `json:"events_total"`
	EventsPage       int               `json:"events_page"`
	EventsPageSize   int               `json:"events_page_size"`
	EventsTotalPages int               `json:"events_total_pages"`
	Credentials      []credentialView  `json:"credentials"`
	RecentRuleMisses []ruleMissRecord  `json:"recent_rule_misses"`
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
			{Method: http.MethodGet, Path: managementEventsWaitRel},
			{Method: http.MethodPost, Path: managementCacheClearRel},
			{Method: http.MethodPost, Path: managementDiagResetRel},
			{Method: http.MethodPost, Path: managementProvFlushRel},
		},
		Resources: []pluginapi.ResourceRoute{{
			Path:        "/app",
			Menu:        "Relay Signature Compat",
			Description: "Anthropic / Gemini 双协议思考签名缓存、跨协议兜底与实时诊断",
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
	if strings.EqualFold(req.Method, http.MethodGet) && (reqPath == resourceAppPath || strings.HasPrefix(reqPath, "/v0/resource/plugins/relay-signature-compat/app")) {
		return okEnvelope(managementPageResponse())
	}
	if strings.EqualFold(req.Method, http.MethodGet) && (reqPath == managementStatusRel || reqPath == managementStatusAbs) {
		return okEnvelope(jsonMgmtResponse(http.StatusOK, buildStatus(query)))
	}
	if strings.EqualFold(req.Method, http.MethodGet) && (reqPath == managementEventsWaitRel || reqPath == managementEventsWaitAbs) {
		since := parseUint64Query(query, "since")
		mask := parseDomainMask(query.Get("domains"))
		timeout := parseLongPollTimeout(query)
		res := mgmtHub.wait(since, mask, timeout, req.HostCallbackID)
		return okEnvelope(jsonMgmtResponse(http.StatusOK, res))
	}
	if strings.EqualFold(req.Method, http.MethodPost) && (reqPath == managementCacheClearRel || reqPath == managementCacheClearAbs) {
		mu.Lock()
		cleared := len(saved)
		clearedProv := len(sigOwner)
		clearedRevoked := len(revokedSig)
		cacheGen++
		saved = map[digest]entry{}
		byTurn = map[digest]turnSlot{}
		byCrossSeq = map[digest]turnSlot{}
		byCrossTurn = map[digest]turnSlot{}
		sigOwner = map[digest]sigOwnerRecord{}
		revokedSig = map[digest]sigOwnerRecord{}
		scopeBlockedUntil = map[digest]time.Time{}
		globalFallbackBlockedUntil = time.Time{}
		savedBytes = 0
		shouldClearDisk := provEnabled && provPath != ""
		if shouldClearDisk {
			provDirty = true
			provDirtySeq++
		}
		mu.Unlock()
		if shouldClearDisk {
			_, _, _, _ = flushProvenanceSnapshot("clear")
		}
		mgmtHub.publish(domainCache)
		return okEnvelope(jsonMgmtResponse(http.StatusOK, map[string]any{
			"status":             "ok",
			"cleared":            cleared,
			"cleared_provenance": clearedProv,
			"cleared_revoked":    clearedRevoked,
		}))
	}
	if strings.EqualFold(req.Method, http.MethodPost) && (reqPath == managementProvFlushRel || reqPath == managementProvFlushAbs) {
		mu.Lock()
		enabled := provEnabled
		storePath := provPath
		mu.Unlock()
		if !enabled || storePath == "" {
			return okEnvelope(jsonMgmtResponse(http.StatusOK, map[string]any{
				"status":  "disabled",
				"flushed": false,
				"entries": 0,
				"bytes":   0,
			}))
		}
		flushed, entries, bytesWritten, errFlush := flushProvenanceSnapshot("manual")
		if errFlush != nil {
			return okEnvelope(jsonMgmtResponse(http.StatusInternalServerError, map[string]any{
				"status":  "error",
				"flushed": false,
				"error":   sanitizeStoreError(errFlush),
			}))
		}
		if flushed {
			mgmtHub.publish(domainCache)
		}
		return okEnvelope(jsonMgmtResponse(http.StatusOK, map[string]any{
			"status":  "ok",
			"flushed": flushed,
			"entries": entries,
			"bytes":   bytesWritten,
			"path":    storePath,
		}))
	}
	if strings.EqualFold(req.Method, http.MethodPost) && (reqPath == managementDiagResetRel || reqPath == managementDiagResetAbs) {
		mu.Lock()
		eventCounts = map[string]uint64{}
		recentEvents = make([]diagEvent, recentEventsCap)
		recentCursor = 0
		recentFull = false
		recentRuleMisses = map[string]*ruleMissRecord{}
		mu.Unlock()
		mgmtHub.publish(domainEvents)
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
	case "cache_hit", "cache_hit_turn", "cache_hit_pool", "restored", "cross_protocol_fallback", "signature_revoked", "cache_miss", "cache_miss_empty", "result_mismatch":
		return "replay"
	case "captured", "provenance_recorded", "provenance_loaded", "provenance_flushed", "translation_pending", "translated", "cache_evicted", "cache_expired", "reconfigured", "reconfigure_noop":
		return "capture"
	case "cache_full", "inflight_limit", "ambiguous", "provenance_load_error", "provenance_flush_error":
		return "issue"
	default:
		if strings.HasPrefix(ev, "capture_") {
			return "issue"
		}
		return "skip"
	}
}

func isSupportedProvider(prov string) bool {
	switch strings.ToLower(strings.TrimSpace(prov)) {
	case "claude", "anthropic", "vertex", "gemini", "aistudio":
		return true
	default:
		return false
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
	sigOwnerCnt := len(sigOwner)
	revokedSigCnt := len(revokedSig)
	provEnabledSnap := provEnabled
	provPathSnap := provPath
	provDirtySnap := provDirty
	provFileBytesSnap := provFileBytes
	provLoadedCntSnap := provLoadedCount
	provLastLoadedSnap := provLastLoadedAt
	provLastFlushedSnap := provLastFlushedAt
	provLastErrSnap := provLastError
	counts := make(map[string]uint64, len(eventCounts))
	for k, v := range eventCounts {
		counts[k] = v
	}
	missesOut := make([]ruleMissRecord, 0, len(recentRuleMisses))
	for _, rec := range recentRuleMisses {
		missesOut = append(missesOut, *rec)
	}
	allEvents := snapshotRecentEventsLocked()
	revSnap := mgmtHub.snapshot()
	mu.Unlock()

	sort.Slice(missesOut, func(i, j int) bool {
		if missesOut[i].LastSeenMs != missesOut[j].LastSeenMs {
			return missesOut[i].LastSeenMs > missesOut[j].LastSeenMs
		}
		return missesOut[i].Count > missesOut[j].Count
	})

	events, eventsTotal, eventsPage, eventsPageSize, eventsTotalPages := paginateEvents(allEvents, query)

	rulesOut := cfgSnap.Rules
	if rulesOut == nil {
		rulesOut = []rule{}
	}
	fbMode := cfgSnap.CrossProtocolFallback
	if fbMode == "" {
		fbMode = fallbackModeAuto
	}
	pMode := cfgSnap.ProvenancePersistence
	if pMode == "" {
		pMode = persistenceModeAuto
	}
	provTTL := limSnap.ProvenanceTTL
	if provTTL <= 0 {
		provTTL = defaultProvenanceTTL
	}
	provFlushInterval := limSnap.ProvenanceFlushInterval
	if provFlushInterval <= 0 {
		provFlushInterval = defaultProvenanceFlushInterval
	}
	hits := counts["cache_hit"] + counts["cache_hit_turn"] + counts["cache_hit_pool"]
	misses := counts["cache_miss"] + counts["cache_miss_empty"]
	hitRate := 0.0
	if hits+misses > 0 {
		hitRate = float64(hits) / float64(hits+misses)
	}
	lastLoadedStr := ""
	if !provLastLoadedSnap.IsZero() {
		lastLoadedStr = provLastLoadedSnap.Format(time.RFC3339)
	}
	lastFlushedStr := ""
	if !provLastFlushedSnap.IsZero() {
		lastFlushedStr = provLastFlushedSnap.Format(time.RFC3339)
	}

	resp := statusResponse{
		Version:        pluginVersion,
		StartedAt:      startSnap.Format(time.RFC3339),
		ReconfiguredAt: reconfSnap.Format(time.RFC3339),
		Revision:       revSnap,
		Config: configView{
			Diagnostics:             cfgSnap.Diagnostics,
			CrossProtocolFallback:   fbMode,
			CaptureTimeout:          formatDuration(limSnap.Timeout),
			CacheTTL:                formatDuration(limSnap.TTL),
			MaxResponseKiB:          int(limSnap.KiB),
			ProvenanceTTL:           formatDuration(provTTL),
			ProvenancePersistence:   pMode,
			ProvenanceFile:          cfgSnap.ProvenanceFile,
			ProvenanceFlushInterval: formatDuration(provFlushInterval),
			LegacyMode:              cfgSnap.legacy,
			Rules:                   rulesOut,
		},
		Runtime: runtimeView{
			ActiveCount:             activeCnt,
			ActiveCap:               maxActiveAttempts,
			ActiveTranslated:        activeTransSnap,
			ActiveDirect:            activeDirectSnap,
			ActiveBytes:             activeBufBytes,
			ActiveBudgetBytes:       retainedBudget,
			SavedCount:              savedCnt,
			SavedCap:                maxSavedEntries,
			SavedBytes:              savedBufBytes,
			SavedBudgetBytes:        retainedBudget,
			SigOwnerCount:           sigOwnerCnt,
			SigOwnerCap:             maxSigOwnerEntries,
			RevokedSigCount:         revokedSigCnt,
			RevokedSigCap:           maxRevokedSigEntries,
			HitRate:                 hitRate,
			ProvenanceStoreEnabled:  provEnabledSnap,
			ProvenanceStorePath:     provPathSnap,
			ProvenanceDirty:         provDirtySnap,
			ProvenanceFileBytes:     provFileBytesSnap,
			ProvenanceLoadedCount:   provLoadedCntSnap,
			ProvenanceLastLoadedAt:  lastLoadedStr,
			ProvenanceLastFlushedAt: lastFlushedStr,
			ProvenanceLastError:     provLastErrSnap,
		},
		Counters:         counts,
		Events:           events,
		EventsTotal:      eventsTotal,
		EventsPage:       eventsPage,
		EventsPageSize:   eventsPageSize,
		EventsTotalPages: eventsTotalPages,
		Credentials:      []credentialView{},
		RecentRuleMisses: missesOut,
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
	authFiles, errFiles := fetchHostAuthFiles()
	if errModels != nil && errFiles != nil {
		return resp
	}

	fileByIdx := map[string]pluginapi.HostAuthFileEntry{}
	foundIdx := map[string]string{}
	for _, f := range authFiles {
		idx := strings.TrimSpace(f.AuthIndex)
		if idx == "" {
			continue
		}
		fileByIdx[idx] = f
		if prov := strings.TrimSpace(f.Provider); prov != "" {
			foundIdx[idx] = prov
		}
	}

	seenCred := map[string]bool{}
	creds := make([]credentialView, 0, len(authModels)+len(authFiles))
	buildCred := func(idx, prov, id string, rawModels []string, f pluginapi.HostAuthFileEntry, hasFile bool) credentialView {
		kind := "api_key"
		if hasFile {
			acctType := strings.ToLower(strings.TrimSpace(f.AccountType))
			switch acctType {
			case "api_key":
				kind = "api_key"
			case "service_account", "vertex":
				kind = "service_account"
			default:
				if !strings.Contains(id, ":apikey:") && !strings.HasSuffix(strings.ToLower(id), ":apikey") {
					kind = "oauth"
				}
			}
		}
		shortIdx := idx
		if len(shortIdx) > 8 {
			shortIdx = shortIdx[:8]
		}
		email := ""
		name := ""
		note := ""
		if hasFile {
			if kind == "oauth" {
				email = strings.TrimSpace(f.Email)
			}
			name = safeFileBaseName(f.Name)
			note = truncateCleanText(f.Note, 120)
		}
		// Never expose raw credential IDs or arbitrary file labels that could contain secrets.
		label := fmt.Sprintf("%s %s (%s)", prov, kindLabel(kind), shortIdx)
		if email != "" {
			label = email
		} else if name != "" {
			label = name
		}
		models := append([]string(nil), rawModels...)
		sort.Strings(models)
		if models == nil {
			models = []string{}
		}
		status := strings.TrimSpace(f.Status)
		disabled := f.Disabled || strings.EqualFold(status, "disabled")
		if status == "" {
			if disabled {
				status = "disabled"
			} else if f.Unavailable {
				status = "unavailable"
			} else {
				status = "active"
			}
		}
		return credentialView{
			AuthIndex:   idx,
			Kind:        kind,
			Provider:    prov,
			Label:       label,
			Name:        name,
			Email:       email,
			Note:        note,
			BaseURL:     sanitizeBaseURL(f.BaseURL),
			Status:      status,
			Disabled:    disabled,
			Unavailable: f.Unavailable,
			Priority:    f.Priority,
			Models:      models,
		}
	}

	for _, m := range authModels {
		idx := strings.TrimSpace(m.AuthIndex)
		if idx == "" {
			continue
		}
		prov := strings.TrimSpace(m.Provider)
		foundIdx[idx] = prov
		if !isSupportedProvider(prov) && !configuredIdx[idx] {
			continue
		}
		f, hasFile := fileByIdx[idx]
		creds = append(creds, buildCred(idx, prov, m.ID, m.Models, f, hasFile))
		seenCred[idx] = true
	}

	// Include file-backed credentials (e.g. disabled OAuth/Vertex files) even when omitted from host.auth.models.
	for _, f := range authFiles {
		idx := strings.TrimSpace(f.AuthIndex)
		if idx == "" || seenCred[idx] {
			continue
		}
		prov := strings.TrimSpace(f.Provider)
		if !isSupportedProvider(prov) && !configuredIdx[idx] {
			continue
		}
		creds = append(creds, buildCred(idx, prov, f.ID, nil, f, true))
		seenCred[idx] = true
	}

	sort.Slice(creds, func(i, j int) bool {
		if creds[i].Disabled != creds[j].Disabled {
			return !creds[i].Disabled
		}
		if !strings.EqualFold(creds[i].Provider, creds[j].Provider) {
			return strings.ToLower(creds[i].Provider) < strings.ToLower(creds[j].Provider)
		}
		if creds[i].Kind != creds[j].Kind {
			return creds[i].Kind < creds[j].Kind
		}
		if creds[i].Label != creds[j].Label {
			return creds[i].Label < creds[j].Label
		}
		return creds[i].AuthIndex < creds[j].AuthIndex
	})
	resp.Credentials = creds

	var orphaned, unsupported []string
	for idx := range configuredIdx {
		prov, exists := foundIdx[idx]
		if !exists {
			orphaned = append(orphaned, idx)
		} else if !isSupportedProvider(prov) {
			unsupported = append(unsupported, idx+" ("+prov+")")
		}
	}
	sort.Strings(orphaned)
	sort.Strings(unsupported)
	if len(orphaned) > 0 {
		resp.Warnings = append(resp.Warnings, statusWarning{
			Code:   "orphaned_auth_index",
			Detail: strings.Join(orphaned, ", "),
		})
	}
	if len(unsupported) > 0 {
		resp.Warnings = append(resp.Warnings, statusWarning{
			Code:   "unsupported_auth_index",
			Detail: strings.Join(unsupported, ", "),
		})
	}
	return resp
}

func safeFileBaseName(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if s == "" || strings.Contains(s, ":") {
		return ""
	}
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimSpace(s)
	if s == "" || s == "." || s == ".." {
		return ""
	}
	return truncateCleanText(s, 120)
}

func truncateCleanText(raw string, maxRunes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	count := 0
	prevSpace := false
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
				count++
			}
		} else {
			b.WriteRune(r)
			prevSpace = r == ' '
			count++
		}
		if count >= maxRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func kindLabel(kind string) string {
	switch kind {
	case "oauth":
		return "OAuth"
	case "service_account":
		return "Service Account"
	default:
		return "API Key"
	}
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
