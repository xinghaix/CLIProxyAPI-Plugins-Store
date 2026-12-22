package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/store"
)

// OAuthCredential is a read-only auth-file summary focused on OAuth accounts.
type OAuthCredential struct {
	RowKey         string                        `json:"rowKey"`
	FileName       string                        `json:"fileName"`
	DisplayName    string                        `json:"displayName"`
	Email          string                        `json:"email,omitempty"`
	Provider       string                        `json:"provider"`
	AuthID         string                        `json:"authId,omitempty"`
	AuthIndex      string                        `json:"authIndex,omitempty"`
	AuthType       string                        `json:"authType"`
	AccountID      string                        `json:"accountId,omitempty"`
	Status         string                        `json:"status,omitempty"`
	Disabled       bool                          `json:"disabled"`
	Unavailable    bool                          `json:"unavailable,omitempty"`
	Note           string                        `json:"note,omitempty"`
	Path           string                        `json:"path,omitempty"`
	Priority       *int                          `json:"priority,omitempty"`
	Weight         *int                          `json:"weight,omitempty"`
	Source         string                        `json:"source,omitempty"`
	Label          string                        `json:"label,omitempty"`
	BaseURL        string                        `json:"baseUrl,omitempty"`
	ProjectID      string                        `json:"projectId,omitempty"`
	ModTime        string                        `json:"modTime,omitempty"`
	CreatedAt      string                        `json:"createdAt,omitempty"`
	UpdatedAt      string                        `json:"updatedAt,omitempty"`
	LastRefresh    string                        `json:"lastRefresh,omitempty"`
	StatusMessage  string                        `json:"statusMessage,omitempty"`
	Metadata       *store.InspectionAuthMetadata `json:"metadata,omitempty"`
	History        *store.CredentialUsageMetrics `json:"history,omitempty"`
	RecentStatuses []string                      `json:"recentStatuses,omitempty"`
	PlanLabel      string                        `json:"planLabel,omitempty"`
	QuotaWindows   any                           `json:"quotaWindows,omitempty"`
}

// ListOAuthCredentials returns CPA auth-files filtered to OAuth (and oauth2).
// API-key credentials are omitted unless includeAPIKeys is true.
func (r *Runtime) ListOAuthCredentials(ctx context.Context, includeAPIKeys bool) ([]OAuthCredential, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	list := r.authList
	r.mu.Unlock()
	if list == nil {
		return nil, fmt.Errorf("auth list is not available")
	}
	auths, err := list()
	if err != nil {
		return nil, err
	}
	out := make([]OAuthCredential, 0, len(auths))
	for _, auth := range auths {
		authType := inspectionAuthType(auth)
		meta := inspectionAuthMetadataFromEntry(auth, authType)
		provider := strings.ToLower(strings.TrimSpace(firstNonEmpty(auth.Provider, auth.Type)))
		fileName := firstNonEmpty(auth.Name, auth.ID)
		display := firstNonEmpty(auth.Email, auth.ProjectID, auth.Label, auth.Name)
		if display == "" && authType == "oauth" {
			display = auth.Account
		}
		accountID := auth.Account
		if authType == "apikey" {
			accountID = ""
		}
		metaCopy := meta
		out = append(out, OAuthCredential{
			RowKey:        firstNonEmpty(auth.AuthIndex, auth.ID, fileName, provider),
			FileName:      fileName,
			DisplayName:   display,
			Email:         auth.Email,
			Provider:      provider,
			AuthID:        auth.ID,
			AuthIndex:     auth.AuthIndex,
			AuthType:      authType,
			AccountID:     accountID,
			Status:        auth.Status,
			Disabled:      auth.Disabled,
			Unavailable:   meta.Unavailable,
			Note:          meta.Note,
			Path:          meta.Path,
			Priority:      meta.Priority,
			Weight:        meta.Weight,
			Source:        meta.Source,
			Label:         meta.Label,
			BaseURL:       store.SanitizeBaseURL(auth.BaseURL),
			ProjectID:     meta.ProjectID,
			ModTime:       meta.ModTime,
			CreatedAt:     meta.CreatedAt,
			UpdatedAt:     meta.UpdatedAt,
			LastRefresh:   meta.LastRefresh,
			StatusMessage: meta.StatusMessage,
			Metadata:      &metaCopy,
		})
	}

	if r.store != nil && len(out) > 0 {
		identities := make([]store.CredentialIdentity, len(out))
		for i, c := range out {
			identities[i] = store.CredentialIdentity{
				Key:       c.RowKey,
				AuthIndex: c.AuthIndex,
				AuthID:    c.AuthID,
				FileName:  c.FileName,
				Source:    c.Source,
				Provider:  c.Provider,
				AuthType:  c.AuthType,
			}
		}
		if enrichments, err := r.store.EnrichCredentials(ctx, identities, 90*24*3600*1000); err == nil && enrichments != nil {
			for i := range out {
				if enr, ok := enrichments[out[i].RowKey]; ok && enr != nil {
					out[i].History = enr.History
					out[i].RecentStatuses = enr.RecentStatuses
					if enr.PlanLabel != "" {
						out[i].PlanLabel = enr.PlanLabel
					}
					if enr.QuotaWindows != nil {
						out[i].QuotaWindows = enr.QuotaWindows
					}
				}
			}
		}
	}

	// Resolve against all identities before hiding API keys, otherwise a shared
	// filename with unknown auth type falsely becomes an unambiguous OAuth match.
	if !includeAPIKeys {
		filtered := out[:0]
		for _, c := range out {
			if c.AuthType == "oauth" {
				filtered = append(filtered, c)
			}
		}
		out = filtered
	}
	return out, nil
}

// AnalyticsTimeZone returns the plugin-configurable timezone used by Inspection
// scheduling (and monitoring analytics buckets) when the client omits one.
func (r *Runtime) AnalyticsTimeZone() string {
	return strings.TrimSpace(r.CodexInspectionSettings().Schedule.TimeZone)
}

// AuthDisplayMetadata holds non-secret display metadata (provider display name
// and sanitized upstream base URL) for enriching Monitoring analytics rows.
type AuthDisplayMetadata struct {
	ProviderName string
	BaseURL      string
	Label        string
}

func looksLikeAPIKeySecret(value string) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range []string{"sk-", "sk_", "aiza", "gsk_", "xai-", "ant-", "rk-", "pk-"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if strings.Contains(trimmed, "****") || strings.Contains(trimmed, "••••") || strings.Contains(trimmed, "...") {
		return true
	}
	return false
}

func isSyntheticAPIKeyLabel(value string) bool {
	lower := strings.ToLower(strings.TrimSpace(value))
	if lower == "" {
		return true
	}
	return strings.HasSuffix(lower, "-apikey") ||
		strings.HasSuffix(lower, "-api-key") ||
		strings.HasSuffix(lower, "_apikey") ||
		strings.HasSuffix(lower, "_api_key")
}

func isGenericBuiltinProvider(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "unknown", "api", "apikey", "api_key", "api-key", "oauth", "oauth2",
		"openai-compatibility", "openai-compat", "openai_compat", "openai",
		"claude", "anthropic", "codex", "gemini", "gemini-cli", "gemini-interactions",
		"vertex", "antigravity", "xai", "meta":
		return true
	default:
		return false
	}
}

func extractCustomProviderDisplayName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || looksLikeAPIKeySecret(trimmed) {
		return ""
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range []string{"openai-compatible-", "openai-compatibility-", "openai-compat-"} {
		if strings.HasPrefix(lower, prefix) {
			trimmed = strings.TrimSpace(trimmed[len(prefix):])
			break
		}
	}
	if trimmed == "" || looksLikeAPIKeySecret(trimmed) || isGenericBuiltinProvider(trimmed) || isSyntheticAPIKeyLabel(trimmed) {
		return ""
	}
	return trimmed
}

func resolveAPIKeyProviderDisplayName(auth pluginapi.HostAuthFileEntry) string {
	if label := strings.TrimSpace(auth.Label); label != "" && !looksLikeAPIKeySecret(label) && !strings.EqualFold(label, "unknown") && !isSyntheticAPIKeyLabel(label) {
		return label
	}
	if acctID := strings.TrimSpace(auth.AccountID); acctID != "" && !looksLikeAPIKeySecret(acctID) && !strings.EqualFold(acctID, "unknown") {
		return acctID
	}
	return extractCustomProviderDisplayName(auth.Provider)
}

// EnrichAnalyticsDisplayMetadata attaches provider_name and sanitized base_url
// from host auth metadata to analytics events and account_api_key_stats rows so
// historical API-key rows also display provider name and upstream endpoint.
func (r *Runtime) EnrichAnalyticsDisplayMetadata(result map[string]any) {
	if r == nil || result == nil {
		return
	}
	var auths []pluginapi.HostAuthFileEntry
	r.mu.Lock()
	list := r.authList
	r.mu.Unlock()
	if list != nil {
		if fetched, err := list(); err == nil {
			auths = fetched
		}
	}
	byIndex := make(map[string]AuthDisplayMetadata, len(auths))
	byID := make(map[string]AuthDisplayMetadata, len(auths))
	byName := make(map[string]AuthDisplayMetadata, len(auths))
	for _, auth := range auths {
		authType := inspectionAuthType(auth)
		meta := AuthDisplayMetadata{
			BaseURL: store.SanitizeBaseURL(auth.BaseURL),
			Label:   strings.TrimSpace(auth.Label),
		}
		if authType != "oauth" {
			meta.ProviderName = resolveAPIKeyProviderDisplayName(auth)
		} else if meta.Label != "" && !looksLikeAPIKeySecret(meta.Label) && !isSyntheticAPIKeyLabel(meta.Label) {
			meta.ProviderName = meta.Label
		}
		if meta.ProviderName == "" && meta.BaseURL == "" {
			continue
		}
		if key := strings.TrimSpace(auth.AuthIndex); key != "" {
			byIndex[key] = meta
		}
		if key := strings.TrimSpace(auth.ID); key != "" {
			byID[key] = meta
		}
		if key := strings.TrimSpace(auth.Name); key != "" {
			byName[key] = meta
			if base := filepath.Base(key); base != "" && base != "." && base != "/" {
				if _, exists := byName[base]; !exists {
					byName[base] = meta
				}
			}
		}
	}
	lookup := func(row map[string]any) (AuthDisplayMetadata, bool) {
		if idx := strings.TrimSpace(fmt.Sprint(row["auth_index"])); idx != "" && idx != "<nil>" {
			if m, ok := byIndex[idx]; ok {
				return m, true
			}
		}
		for _, field := range []string{"auth_id", "auth_file_snapshot"} {
			if val := strings.TrimSpace(fmt.Sprint(row[field])); val != "" && val != "<nil>" {
				if m, ok := byID[val]; ok {
					return m, true
				}
				if m, ok := byName[val]; ok {
					return m, true
				}
				if base := filepath.Base(val); base != "" && base != "." && base != "/" {
					if m, ok := byName[base]; ok {
						return m, true
					}
				}
			}
		}
		return AuthDisplayMetadata{}, false
	}
	apply := func(rows []map[string]any) {
		for _, row := range rows {
			if row == nil {
				continue
			}
			authType := normalizeInspectionAuthType(fmt.Sprint(row["auth_type"]))
			meta, matched := lookup(row)
			if matched {
				if curBase, _ := row["base_url"].(string); strings.TrimSpace(curBase) == "" && meta.BaseURL != "" {
					row["base_url"] = meta.BaseURL
				}
				if curName, _ := row["provider_name"].(string); strings.TrimSpace(curName) == "" && meta.ProviderName != "" {
					row["provider_name"] = meta.ProviderName
				}
			}
			// Fallback for non-OAuth (API-key) rows using persisted account_id or
			// custom provider name (e.g. openai-compatible-<name>) even if host.auth.list
			// omits config-backed credentials or the credential was later removed.
			if authType != "oauth" {
				if curName, _ := row["provider_name"].(string); strings.TrimSpace(curName) == "" {
					if acctID, _ := row["account_id"].(string); strings.TrimSpace(acctID) != "" && !looksLikeAPIKeySecret(acctID) {
						row["provider_name"] = strings.TrimSpace(acctID)
					}
				}
				if curName, _ := row["provider_name"].(string); strings.TrimSpace(curName) == "" {
					for _, field := range []string{"provider", "auth_provider_snapshot"} {
						if p, _ := row[field].(string); p != "" {
							if extracted := extractCustomProviderDisplayName(p); extracted != "" {
								row["provider_name"] = extracted
								break
							}
						}
					}
				}
			}
		}
	}
	if eventsObj, ok := result["events"].(map[string]any); ok {
		if items, ok := eventsObj["items"].([]map[string]any); ok {
			apply(items)
		}
	}
	if drillObj, ok := result["drilldown_preview"].(map[string]any); ok {
		if items, ok := drillObj["items"].([]map[string]any); ok {
			apply(items)
		}
	}
	if acctRows, ok := result["account_api_key_stats"].([]map[string]any); ok {
		apply(acctRows)
	}
	if failRows, ok := result["recent_failures"].([]map[string]any); ok {
		apply(failRows)
	}
}
