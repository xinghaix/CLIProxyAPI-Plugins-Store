package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	targetFormatClaude = "claude"
	targetFormatGemini = "gemini"

	geminiBypassSentinel           = "skip_thought_signature_validator"
	geminiContextBypass            = "context_engineering_is_the_way_to_go"
	claudeGeminiBypassThinkingText = "..."
	cpaGeminiCarrierPfx     = "cpa-gemini-carrier-v1:"
	cpaGeminiRespCarrierPfx = "cpa-gemini-responses-carrier-v1:"
	cpaCommentaryMarker     = "cpa:commentary:v1"

	maxSigOwnerEntries   = 16384
	maxRevokedSigEntries = 4096
	maxOwnersPerSig      = 8
	maxGeminiStreamParts = 256
	geminiPartOverhead   = 256
)

func isSupportedTargetFormat(format string) bool {
	return format == targetFormatClaude || format == targetFormatGemini
}

// --- Bounded multi-owner signature provenance ---

type sigOwnerScope struct {
	authID         string
	targetFormat   string
	model          string
	requestedModel string
	expires        time.Time
}

type sigOwnerRecord struct {
	owners []sigOwnerScope
	seq    uint64
}

type sigClassification uint8

const (
	sigClassUnknown sigClassification = iota
	sigClassLocal
	sigClassKnownForeign
	sigClassExplicitForeign
	sigClassSentinel
)

func sigDigest(sig string) digest {
	return sha256.Sum256([]byte(sig))
}

func sigDigests(sigs []string) []digest {
	if len(sigs) == 0 {
		return nil
	}
	out := make([]digest, 0, len(sigs))
	seen := make(map[digest]struct{}, len(sigs))
	for _, raw := range sigs {
		s := normalizeSigPayload(raw)
		if s == "" || isGeminiBypassSentinel(s) {
			continue
		}
		d := sigDigest(s)
		if _, dup := seen[d]; dup {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	if len(out) == 0 {
		return nil
	}
	if len(out) == cap(out) {
		return out
	}
	compact := make([]digest, len(out))
	copy(compact, out)
	return compact
}

// isAdmissibleGeminiReplaySig validates whether a captured Gemini signature may enter
// replay cache or provenance (P1-F03): rejects bypass sentinels, CPA carriers,
// commentary markers, explicit non-Gemini/Vertex provider prefixes, and implausible shapes.
func isAdmissibleGeminiReplaySig(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || isGeminiBypassSentinel(trimmed) {
		return false
	}
	if strings.HasPrefix(trimmed, cpaGeminiCarrierPfx) || trimmed == cpaCommentaryMarker {
		return false
	}
	prefix, payload := splitProviderPrefix(trimmed)
	if prefix != "" && prefix != "gemini" && prefix != "vertex" {
		return false
	}
	if payload == "" || isGeminiBypassSentinel(payload) {
		return false
	}
	if strings.HasPrefix(payload, cpaGeminiCarrierPfx) || payload == cpaCommentaryMarker {
		return false
	}
	return isPlausibleGeminiSignature(trimmed)
}

// marshalJSONCompact encodes v without HTML-escaping <, >, & so protective scrubbing
// does not spuriously inflate payloads near maxRequestBytes.
func marshalJSONCompact(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return b, nil
}

func isGeminiBypassSentinel(sig string) bool {
	s := strings.TrimSpace(sig)
	return s == geminiBypassSentinel || s == geminiContextBypass
}

// splitProviderPrefix extracts an optional "provider#" prefix matching CPA's
// SignaturePayloadWithoutProviderPrefix convention.
func splitProviderPrefix(raw string) (prefix, payload string) {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '#'); idx > 0 && idx < 24 {
		p := strings.ToLower(s[:idx])
		switch p {
		case "gemini", "vertex", "claude", "anthropic", "gpt", "openai", "grok", "kimi", "meta", "swe":
			return p, s[idx+1:]
		}
	}
	return "", s
}

func normalizeSigPayload(raw string) string {
	_, payload := splitProviderPrefix(raw)
	return strings.TrimSpace(payload)
}

func isPlausibleGeminiSignature(raw string) bool {
	_, s := splitProviderPrefix(raw)
	if len(s) < 11 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c >= 0x7f {
			return false
		}
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if decoded, err := enc.DecodeString(s); err == nil && len(decoded) >= 8 {
			return true
		}
	}
	return false
}

func pruneExpiredOwners(owners []sigOwnerScope, now time.Time) []sigOwnerScope {
	n := 0
	for _, o := range owners {
		if now.Before(o.expires) {
			owners[n] = o
			n++
		}
	}
	return owners[:n]
}

// recordSigOwnerLocked upserts a signature owner scope into the bounded multi-owner
// provenance map without clobbering other credentials/protocols that observed the same digest.
func recordSigOwnerLocked(sigs []string, authID, targetFormat, model string, exp, now time.Time) {
	recordSigOwnerWithAliasLocked(sigs, authID, targetFormat, model, "", exp, now)
}

func recordSigOwnerWithAliasLocked(sigs []string, authID, targetFormat, model, requestedModel string, exp, now time.Time) {
	if authID == "" || !isSupportedTargetFormat(targetFormat) || len(sigs) == 0 {
		return
	}
	if sigOwner == nil {
		sigOwner = map[digest]sigOwnerRecord{}
	}
	reqAlias := strings.TrimSpace(requestedModel)
	if reqAlias == model {
		reqAlias = ""
	}
	dirty := false
	for _, raw := range sigs {
		sig := normalizeSigPayload(raw)
		if sig == "" || isGeminiBypassSentinel(sig) {
			continue
		}
		k := sigDigest(sig)
		// Clear any prior revocation for this exact (digest, authID, targetFormat, model)
		// if upstream legitimately minted the signature again.
		if revRec, isRev := revokedSig[k]; isRev {
			kept := revRec.owners[:0]
			removed := false
			for _, o := range revRec.owners {
				if !now.Before(o.expires) || (o.authID == authID && o.targetFormat == targetFormat && o.model == model) {
					removed = true
					continue
				}
				kept = append(kept, o)
			}
			if removed {
				dirty = true
				if len(kept) == 0 {
					delete(revokedSig, k)
				} else {
					revRec.owners = kept
					revokedSig[k] = revRec
				}
			}
		}
		rec, exists := sigOwner[k]
		if exists {
			prevLen := len(rec.owners)
			rec.owners = pruneExpiredOwners(rec.owners, now)
			if len(rec.owners) != prevLen {
				dirty = true
			}
		} else if len(sigOwner) >= maxSigOwnerEntries {
			evictOldestSigOwnerLocked(now)
			dirty = true
		}
		updated := false
		for i := range rec.owners {
			if rec.owners[i].authID == authID && rec.owners[i].targetFormat == targetFormat && rec.owners[i].model == model {
				if exp.After(rec.owners[i].expires) {
					rec.owners[i].expires = exp
					dirty = true
				}
				if reqAlias != "" && rec.owners[i].requestedModel != reqAlias {
					rec.owners[i].requestedModel = reqAlias
					dirty = true
				}
				updated = true
				break
			}
		}
		if !updated {
			scope := sigOwnerScope{authID: authID, targetFormat: targetFormat, model: model, requestedModel: reqAlias, expires: exp}
			if len(rec.owners) >= maxOwnersPerSig {
				victim := 0
				for i := 1; i < len(rec.owners); i++ {
					if rec.owners[i].expires.Before(rec.owners[victim].expires) {
						victim = i
					}
				}
				rec.owners[victim] = scope
			} else {
				rec.owners = append(rec.owners, scope)
			}
			dirty = true
		}
		lruSeq++
		rec.seq = lruSeq
		sigOwner[k] = rec
	}
	if dirty {
		markSigOwnerDirtyLocked(now)
	}
}

func evictOldestFromOwnerMapLocked(m map[digest]sigOwnerRecord, capLimit int, now time.Time) {
	swept := false
	for k, rec := range m {
		rec.owners = pruneExpiredOwners(rec.owners, now)
		if len(rec.owners) == 0 {
			delete(m, k)
			swept = true
		} else {
			m[k] = rec
		}
	}
	if swept && len(m) < capLimit {
		return
	}
	var victim digest
	var minSeq uint64
	first := true
	for k, rec := range m {
		if first || rec.seq < minSeq {
			first = false
			minSeq = rec.seq
			victim = k
		}
	}
	if !first {
		delete(m, victim)
	}
}

func evictOldestSigOwnerLocked(now time.Time) {
	evictOldestFromOwnerMapLocked(sigOwner, maxSigOwnerEntries, now)
}

func evictOldestRevokedSigLocked(now time.Time) {
	evictOldestFromOwnerMapLocked(revokedSig, maxRevokedSigEntries, now)
}

// revokeSigDigestsLocked invalidates signatures that upstream rejected (HTTP 400
// invalid thought/thinking signature) for (authID, targetFormat, model) so the next
// retry scrubs them even when the CPA credential authID did not change (e.g. an
// upstream New-API aggregator rotating sub-channels or upstream signing key rotation).
func revokeSigDigestsLocked(digests []digest, authID, targetFormat, model, requestedModel string, exp, now time.Time) int {
	if authID == "" || !isSupportedTargetFormat(targetFormat) || len(digests) == 0 {
		return 0
	}
	if revokedSig == nil {
		revokedSig = map[digest]sigOwnerRecord{}
	}
	reqAlias := strings.TrimSpace(requestedModel)
	if reqAlias == model {
		reqAlias = ""
	}
	revSet := make(map[digest]struct{}, len(digests))
	revokedCount := 0
	for _, k := range digests {
		if k == (digest{}) {
			continue
		}
		if _, dup := revSet[k]; dup {
			continue
		}
		revSet[k] = struct{}{}

		// 1. Remove matching scope from sigOwner.
		if rec, ok := sigOwner[k]; ok {
			kept := rec.owners[:0]
			for _, o := range rec.owners {
				if !now.Before(o.expires) || (o.authID == authID && o.targetFormat == targetFormat && o.model == model) {
					continue
				}
				kept = append(kept, o)
			}
			if len(kept) == 0 {
				delete(sigOwner, k)
			} else {
				rec.owners = kept
				sigOwner[k] = rec
			}
		}

		// 2. Record negative revocation digest (hash only, zero plaintext).
		rec, exists := revokedSig[k]
		if exists {
			rec.owners = pruneExpiredOwners(rec.owners, now)
		} else if len(revokedSig) >= maxRevokedSigEntries {
			evictOldestRevokedSigLocked(now)
		}
		updated := false
		for i := range rec.owners {
			if rec.owners[i].authID == authID && rec.owners[i].targetFormat == targetFormat && rec.owners[i].model == model {
				if exp.After(rec.owners[i].expires) {
					rec.owners[i].expires = exp
				}
				if reqAlias != "" {
					rec.owners[i].requestedModel = reqAlias
				}
				updated = true
				break
			}
		}
		if !updated {
			scope := sigOwnerScope{authID: authID, targetFormat: targetFormat, model: model, requestedModel: reqAlias, expires: exp}
			if len(rec.owners) >= maxOwnersPerSig {
				victim := 0
				for i := 1; i < len(rec.owners); i++ {
					if rec.owners[i].expires.Before(rec.owners[victim].expires) {
						victim = i
					}
				}
				rec.owners[victim] = scope
			} else {
				rec.owners = append(rec.owners, scope)
			}
		}
		lruSeq++
		rec.seq = lruSeq
		revokedSig[k] = rec
		revokedCount++
	}

	// 3. Evict any cached hot replay entries containing these rejected signatures for this scope (or shared pool).
	var toEvict []digest
	for sk, sv := range saved {
		sameExact := sv.authID == authID && sv.targetFormat == targetFormat && sv.model == model
		if !sameExact && !sameSharedPoolLocked(authID, model, requestedModel, sv.authID, sv.model, sv.requestedModel) {
			continue
		}
		for _, sd := range sv.sigDigests {
			if _, bad := revSet[sd]; bad {
				toEvict = append(toEvict, sk)
				break
			}
		}
	}
	for _, sk := range toEvict {
		evictSavedLocked(sk, now)
	}

	if revokedCount > 0 {
		markSigOwnerDirtyLocked(now)
	}
	return revokedCount
}

// renewSigOwnerDigestsLocked extends TTL only for already-existing matching owner scopes.
// It never decodes cached JSON and never creates or overwrites other owners.
func renewSigOwnerDigestsLocked(digests []digest, authID, targetFormat, model string, newExp, now time.Time) {
	if len(digests) == 0 || authID == "" || !isSupportedTargetFormat(targetFormat) {
		return
	}
	dirty := false
	for _, k := range digests {
		rec, ok := sigOwner[k]
		if !ok {
			continue
		}
		prevLen := len(rec.owners)
		rec.owners = pruneExpiredOwners(rec.owners, now)
		if len(rec.owners) != prevLen {
			dirty = true
		}
		if len(rec.owners) == 0 {
			delete(sigOwner, k)
			continue
		}
		changed := false
		for i := range rec.owners {
			if rec.owners[i].authID == authID && rec.owners[i].targetFormat == targetFormat && rec.owners[i].model == model {
				if newExp.After(rec.owners[i].expires) {
					rec.owners[i].expires = newExp
					changed = true
					dirty = true
				}
			}
		}
		if changed {
			lruSeq++
			rec.seq = lruSeq
		}
		sigOwner[k] = rec
	}
	if dirty {
		markSigOwnerDirtyLocked(now)
	}
}

func classifySigLocked(rawSig, authID, targetFormat, model string, now time.Time) sigClassification {
	return classifySigForTargetLocked(rawSig, authID, targetFormat, model, "", now)
}

func classifySigForTargetLocked(rawSig, authID, targetFormat, model, requestedModel string, now time.Time) sigClassification {
	trimmed := strings.TrimSpace(rawSig)
	if trimmed == "" {
		return sigClassUnknown
	}
	if isGeminiBypassSentinel(trimmed) {
		return sigClassSentinel
	}
	if strings.HasPrefix(trimmed, cpaGeminiCarrierPfx) || trimmed == cpaCommentaryMarker {
		return sigClassExplicitForeign
	}
	prefix, payload := splitProviderPrefix(trimmed)
	if targetFormat == targetFormatGemini && prefix != "" && prefix != "gemini" && prefix != "vertex" {
		return sigClassExplicitForeign
	}
	if targetFormat == targetFormatClaude && prefix != "" && prefix != "claude" && prefix != "anthropic" {
		return sigClassExplicitForeign
	}
	if payload == "" {
		return sigClassExplicitForeign
	}
	if isGeminiBypassSentinel(payload) {
		return sigClassSentinel
	}

	k := sigDigest(payload)
	// Negative-feedback revocation check takes precedence over provenance so
	// upstream-rejected signatures are immediately scrubbed on retry.
	if rrec, hasRev := revokedSig[k]; hasRev {
		prevLen := len(rrec.owners)
		rrec.owners = pruneExpiredOwners(rrec.owners, now)
		revDirty := len(rrec.owners) != prevLen
		if len(rrec.owners) == 0 {
			delete(revokedSig, k)
			if revDirty {
				markSigOwnerDirtyLocked(now)
			}
		} else {
			matchedRev := false
			for i := range rrec.owners {
				o := rrec.owners[i]
				if (o.targetFormat == targetFormat && o.authID == authID && o.model == model) ||
					sameSharedPoolLocked(authID, model, requestedModel, o.authID, o.model, o.requestedModel) {
					matchedRev = true
					break
				}
			}
			revokedSig[k] = rrec
			if revDirty {
				markSigOwnerDirtyLocked(now)
			}
			if matchedRev {
				return sigClassKnownForeign
			}
		}
	}
	if rec, ok := sigOwner[k]; ok {
		prevLen := len(rec.owners)
		rec.owners = pruneExpiredOwners(rec.owners, now)
		dirty := len(rec.owners) != prevLen
		if len(rec.owners) == 0 {
			delete(sigOwner, k)
			if dirty {
				markSigOwnerDirtyLocked(now)
			}
		} else {
			matchedLocal := false
			provTTL := limit.effectiveProvenanceTTL()
			for i := range rec.owners {
				o := rec.owners[i]
				if (o.targetFormat == targetFormat && o.authID == authID && o.model == model) ||
					sameSharedPoolLocked(authID, model, requestedModel, o.authID, o.model, o.requestedModel) {
					matchedLocal = true
					if provTTL > 0 {
						if newExp := now.Add(provTTL); newExp.After(rec.owners[i].expires) {
							rec.owners[i].expires = newExp
							dirty = true
						}
					}
				}
			}
			if matchedLocal {
				lruSeq++
				rec.seq = lruSeq
				sigOwner[k] = rec
				if dirty {
					markSigOwnerDirtyLocked(now)
				}
				return sigClassLocal
			}
			sigOwner[k] = rec
			if dirty {
				markSigOwnerDirtyLocked(now)
			}
			return sigClassKnownForeign
		}
	}
	if targetFormat == targetFormatGemini && !isPlausibleGeminiSignature(trimmed) {
		return sigClassExplicitForeign
	}
	return sigClassUnknown
}

func extractClaudeSignatures(blocks []any) []string {
	var out []string
	for _, raw := range blocks {
		b, _ := raw.(obj)
		if b["type"] == "thinking" {
			if sig, _ := b["signature"].(string); strings.TrimSpace(sig) != "" {
				out = append(out, sig)
			}
		}
	}
	return out
}

func extractClaudeBodySignatureDigests(body obj) []digest {
	if body == nil {
		return nil
	}
	msgs, ok := body["messages"].([]any)
	if !ok {
		return nil
	}
	var sigs []string
	for _, rawMsg := range msgs {
		m, ok := rawMsg.(obj)
		if !ok || m["role"] != "assistant" {
			continue
		}
		if blocks, ok := m["content"].([]any); ok {
			sigs = append(sigs, extractClaudeSignatures(blocks)...)
		}
	}
	return sigDigests(sigs)
}

func extractGeminiBodySignatureDigests(body obj) []digest {
	if body == nil {
		return nil
	}
	contents, ok := body["contents"].([]any)
	if !ok {
		return nil
	}
	var sigs []string
	for _, rawC := range contents {
		c, ok := rawC.(obj)
		if !ok || !isGeminiModelRole(c["role"]) {
			continue
		}
		parts, _ := c["parts"].([]any)
		for _, rawP := range parts {
			p, ok := rawP.(obj)
			if !ok {
				continue
			}
			if sig, has := geminiPartSig(p); has {
				sigs = append(sigs, sig)
			}
		}
	}
	return sigDigests(sigs)
}

// extractCPAResponsesCarrierSig unwraps CPA's Responses API Gemini carrier format:
// "cpa-gemini-responses-carrier-v1:<anchor>:<kind>:<base64(thoughtSignature)>".
func extractCPAResponsesCarrierSig(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, cpaGeminiRespCarrierPfx) {
		return "", false
	}
	rest := trimmed[len(cpaGeminiRespCarrierPfx):]
	parts := strings.SplitN(rest, ":", 3)
	if len(parts) != 3 || strings.TrimSpace(parts[2]) == "" {
		return "", false
	}
	enc := strings.TrimSpace(parts[2])
	for _, decoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if dec, err := decoding.DecodeString(enc); err == nil {
			sig := strings.TrimSpace(string(dec))
			if sig != "" {
				return sig, true
			}
		}
	}
	return "", false
}

func extractOpenAIExtraSig(extra any) (string, bool) {
	em, ok := extra.(obj)
	if !ok {
		return "", false
	}
	if g, ok := em["google"].(obj); ok {
		if s, ok := g["thought_signature"].(string); ok && strings.TrimSpace(s) != "" {
			return s, true
		}
		if s, ok := g["thoughtSignature"].(string); ok && strings.TrimSpace(s) != "" {
			return s, true
		}
	}
	if s, ok := em["thought_signature"].(string); ok && strings.TrimSpace(s) != "" {
		return s, true
	}
	if s, ok := em["thoughtSignature"].(string); ok && strings.TrimSpace(s) != "" {
		return s, true
	}
	return "", false
}

func deleteOpenAIExtraSig(container obj) bool {
	em, ok := container["extra_content"].(obj)
	if !ok {
		return false
	}
	changed := false
	if g, ok := em["google"].(obj); ok {
		if _, has := g["thought_signature"]; has {
			delete(g, "thought_signature")
			changed = true
		}
		if _, has := g["thoughtSignature"]; has {
			delete(g, "thoughtSignature")
			changed = true
		}
		if len(g) == 0 {
			delete(em, "google")
		}
	}
	if _, has := em["thought_signature"]; has {
		delete(em, "thought_signature")
		changed = true
	}
	if _, has := em["thoughtSignature"]; has {
		delete(em, "thoughtSignature")
		changed = true
	}
	if len(em) == 0 {
		delete(container, "extra_content")
	}
	return changed
}

func extractOpenAIChatSignatureDigests(body obj) []digest {
	if body == nil {
		return nil
	}
	msgs, ok := body["messages"].([]any)
	if !ok {
		return nil
	}
	var sigs []string
	for _, rawMsg := range msgs {
		m, ok := rawMsg.(obj)
		if !ok || m["role"] != "assistant" {
			continue
		}
		if s, has := extractOpenAIExtraSig(m["extra_content"]); has {
			sigs = append(sigs, s)
		}
		if tcs, ok := m["tool_calls"].([]any); ok {
			for _, rawTC := range tcs {
				tc, ok := rawTC.(obj)
				if !ok {
					continue
				}
				if s, has := extractOpenAIExtraSig(tc["extra_content"]); has {
					sigs = append(sigs, s)
				}
				if fn, ok := tc["function"].(obj); ok {
					if s, ok := fn["thought_signature"].(string); ok && strings.TrimSpace(s) != "" {
						sigs = append(sigs, s)
					}
				}
			}
		}
	}
	return sigDigests(sigs)
}

func extractResponsesSignatureDigests(body obj) []digest {
	if body == nil {
		return nil
	}
	items, ok := body["input"].([]any)
	if !ok {
		return nil
	}
	var sigs []string
	for _, rawItem := range items {
		it, ok := rawItem.(obj)
		if !ok || it["type"] != "reasoning" {
			continue
		}
		enc, _ := it["encrypted_content"].(string)
		if enc == "" {
			continue
		}
		if inner, ok := extractCPAResponsesCarrierSig(enc); ok {
			sigs = append(sigs, inner)
		} else {
			sigs = append(sigs, enc)
		}
	}
	return sigDigests(sigs)
}

// scrubForeignOpenAIChatLocked scrubs foreign/revoked/strict-unproven thought signatures
// on OpenAI Chat Completions requests when bridge() takes the tool-less/inflight-saturated path.
func scrubForeignOpenAIChatLocked(body obj, authID, targetFormat, model, requestedModel, fallbackMode string, now time.Time) bool {
	if fallbackMode == fallbackModeOff || body == nil {
		return false
	}
	msgs, ok := body["messages"].([]any)
	if !ok {
		return false
	}
	shouldScrub := func(sig string) bool {
		cls := classifySigForTargetLocked(sig, authID, targetFormat, model, requestedModel, now)
		if cls == sigClassKnownForeign || cls == sigClassExplicitForeign {
			return true
		}
		if targetFormat == targetFormatClaude && cls == sigClassSentinel {
			return true
		}
		return targetFormat == targetFormatGemini && fallbackMode == fallbackModeStrict && cls == sigClassUnknown
	}
	changed := false
	for _, rawMsg := range msgs {
		m, ok := rawMsg.(obj)
		if !ok || m["role"] != "assistant" {
			continue
		}
		if s, has := extractOpenAIExtraSig(m["extra_content"]); has && shouldScrub(s) {
			if deleteOpenAIExtraSig(m) {
				changed = true
			}
		}
		if tcs, ok := m["tool_calls"].([]any); ok {
			for _, rawTC := range tcs {
				tc, ok := rawTC.(obj)
				if !ok {
					continue
				}
				if s, has := extractOpenAIExtraSig(tc["extra_content"]); has && shouldScrub(s) {
					if deleteOpenAIExtraSig(tc) {
						changed = true
					}
				}
				if fn, ok := tc["function"].(obj); ok {
					if s, ok := fn["thought_signature"].(string); ok && strings.TrimSpace(s) != "" && shouldScrub(s) {
						delete(fn, "thought_signature")
						changed = true
					}
				}
			}
		}
	}
	return changed
}

// scrubForeignResponsesLocked drops foreign/revoked/strict-unproven CPA Gemini reasoning
// carrier items from OpenAI Responses / Codex requests on the tool-less/inflight-saturated path,
// and unwraps same-pool carriers heading to a Claude target so compat mode never forwards the
// internal carrier envelope string verbatim.
func scrubForeignResponsesLocked(body obj, authID, targetFormat, model, requestedModel, fallbackMode string, now time.Time) (scrubbed bool, unwrapped bool) {
	allowUnwrap := targetFormat == targetFormatClaude && hasSharedPoolLocked(authID, model, requestedModel)
	if (fallbackMode == fallbackModeOff && !allowUnwrap) || body == nil {
		return false, false
	}
	items, ok := body["input"].([]any)
	if !ok || len(items) == 0 {
		return false, false
	}
	nextItems := make([]any, 0, len(items))
	for _, rawItem := range items {
		it, ok := rawItem.(obj)
		if !ok || it["type"] != "reasoning" {
			nextItems = append(nextItems, rawItem)
			continue
		}
		enc, _ := it["encrypted_content"].(string)
		trimmedEnc := strings.TrimSpace(enc)
		if trimmedEnc == "" {
			nextItems = append(nextItems, rawItem)
			continue
		}
		sig, isCarrier := extractCPAResponsesCarrierSig(trimmedEnc)
		if !isCarrier {
			if fallbackMode != fallbackModeOff {
				if targetFormat == targetFormatClaude && (strings.HasPrefix(trimmedEnc, cpaGeminiRespCarrierPfx) || strings.HasPrefix(trimmedEnc, cpaGeminiCarrierPfx)) {
					scrubbed = true
					continue
				}
				// Only inspect/scrub Gemini carriers or known-foreign signatures; avoid touching unrelated native blobs unless known foreign.
				cls := classifySigForTargetLocked(trimmedEnc, authID, targetFormat, model, requestedModel, now)
				if cls == sigClassKnownForeign {
					scrubbed = true
					continue
				}
			}
			nextItems = append(nextItems, rawItem)
			continue
		}
		cls := classifySigForTargetLocked(sig, authID, targetFormat, model, requestedModel, now)
		if targetFormat == targetFormatClaude {
			if allowUnwrap && cls == sigClassLocal && isAdmissibleGeminiReplaySig(sig) {
				if bare := normalizeSigPayload(sig); bare != "" {
					itCopy := maps.Clone(it)
					itCopy["encrypted_content"] = bare
					nextItems = append(nextItems, itCopy)
					unwrapped = true
					continue
				}
			}
			if fallbackMode != fallbackModeOff {
				scrubbed = true
				continue
			}
			nextItems = append(nextItems, rawItem)
			continue
		}
		if fallbackMode != fallbackModeOff {
			scrub := cls == sigClassKnownForeign || cls == sigClassExplicitForeign ||
				(targetFormat == targetFormatGemini && fallbackMode == fallbackModeStrict && cls == sigClassUnknown)
			if scrub {
				scrubbed = true
				continue
			}
		}
		nextItems = append(nextItems, rawItem)
	}
	if !scrubbed && !unwrapped {
		return false, false
	}
	body["input"] = nextItems
	return scrubbed, unwrapped
}

// isSignatureRejectionError detects upstream HTTP 400 (or 502 wrapping 400) errors
// reporting an invalid/corrupted thought or thinking signature. It intentionally avoids
// matching "missing thought_signature" errors (even when Google's JSON payload includes
// `"status":"INVALID_ARGUMENT"`) so valid local signatures are never falsely revoked.
func isSignatureRejectionError(statusCode int, errText string) bool {
	if statusCode != 400 && statusCode != 502 {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(errText))
	if low == "" {
		return false
	}
	if strings.Contains(low, "missing a thought_signature") ||
		strings.Contains(low, "missing thought_signature") ||
		strings.Contains(low, "missing a thoughtsignature") ||
		strings.Contains(low, "missing thoughtsignature") ||
		strings.Contains(low, "missing thinking signature") ||
		strings.Contains(low, "missing a thinking signature") {
		return false
	}
	if strings.Contains(low, "invalid thought signature") ||
		strings.Contains(low, "corrupted thought signature") ||
		strings.Contains(low, "invalid thinking signature") ||
		strings.Contains(low, "thinking_signature_invalid") ||
		strings.Contains(low, "invalid signature in thinking") {
		return true
	}
	hasSigWord := strings.Contains(low, "thought_signature") ||
		strings.Contains(low, "thoughtsignature") ||
		(strings.Contains(low, "signature") && (strings.Contains(low, "thinking") || strings.Contains(low, "thought")))
	if !hasSigWord {
		return false
	}
	// Strip Google's generic gRPC status `"INVALID_ARGUMENT"` before checking for "invalid"
	// so unrelated 400 INVALID_ARGUMENT errors mentioning thought_signature never false-match.
	scrubbedStatus := strings.ReplaceAll(low, "invalid_argument", "")
	return strings.Contains(scrubbedStatus, "invalid") || strings.Contains(scrubbedStatus, "corrupt") || strings.Contains(scrubbedStatus, "mismatch")
}

// classifyModelProviderFamily mirrors CPA's SignatureProviderFromModelName precedence
// (trailing '/' segment first, scanning ':'-separated components right-to-left) so
// relay-signature-compat agrees with CPA's ClaudeExecutor sanitizer on whether an
// Anthropic-protocol target actually routes to a Gemini model family.
func classifyModelProviderFamily(modelName string) string {
	lower := strings.ToLower(strings.TrimSpace(modelName))
	if lower == "" {
		return "unknown"
	}
	tail := lower
	if idx := strings.LastIndexByte(lower, '/'); idx >= 0 && idx < len(lower)-1 {
		tail = lower[idx+1:]
	}
	for end := len(tail); end > 0; {
		sep := strings.LastIndexByte(tail[:end], ':')
		part := tail[sep+1 : end]
		if part != "" {
			if fam := classifyModelNameToken(part); fam != "unknown" {
				return fam
			}
		}
		if sep < 0 {
			break
		}
		end = sep
	}
	if tail != lower {
		return classifyModelNameToken(lower)
	}
	return "unknown"
}

func classifyModelNameToken(lower string) string {
	switch {
	case strings.Contains(lower, "claude") ||
		strings.HasPrefix(lower, "anthropic/") ||
		strings.Contains(lower, "/anthropic/") ||
		strings.HasPrefix(lower, "fable-") ||
		strings.HasPrefix(lower, "opus-") ||
		strings.HasPrefix(lower, "sonnet-") ||
		strings.HasPrefix(lower, "haiku-"):
		return "claude"
	case strings.Contains(lower, "gemini"):
		return "gemini"
	case strings.Contains(lower, "gpt") ||
		strings.Contains(lower, "openai") ||
		strings.Contains(lower, "codex") ||
		strings.HasPrefix(lower, "o1") ||
		strings.HasPrefix(lower, "o3") ||
		strings.HasPrefix(lower, "o4"):
		return "gpt"
	case strings.Contains(lower, "kimi") ||
		strings.Contains(lower, "moonshot") ||
		strings.HasPrefix(lower, "k2") ||
		strings.HasPrefix(lower, "k3"):
		return "kimi"
	case strings.Contains(lower, "grok"):
		return "grok"
	case strings.Contains(lower, "swe-"):
		return "swe"
	default:
		return "unknown"
	}
}

// isGeminiBackedClaudeTarget reports whether a ToFormat=="claude" request targets an
// Anthropic-protocol relay backed by Google Gemini (e.g. gemini-4-neon-cc-format, or
// an opaque upstream relay alias mapped from RequestedModel "gemini-4-neon").
// Native Claude upstreams (even if mapped from a gemini-* RequestedModel) return false.
func isGeminiBackedClaudeTarget(model, requestedModel string) bool {
	switch classifyModelProviderFamily(model) {
	case "gemini":
		return true
	case "unknown":
		return classifyModelProviderFamily(requestedModel) == "gemini"
	default:
		return false
	}
}

func claudeBlocksHaveToolUse(blocks []any) bool {
	for _, raw := range blocks {
		if b, ok := raw.(obj); ok && b["type"] == "tool_use" {
			return true
		}
	}
	return false
}

func claudeBlocksHaveNonEmptyThinking(blocks []any) bool {
	for _, raw := range blocks {
		b, ok := raw.(obj)
		if !ok || b["type"] != "thinking" {
			continue
		}
		if txt, _ := b["thinking"].(string); strings.TrimSpace(txt) != "" && strings.TrimSpace(txt) != claudeGeminiBypassThinkingText {
			return true
		}
	}
	return false
}

func geminiPartsHaveNonEmptyThought(parts []any) bool {
	for _, raw := range parts {
		p, ok := raw.(obj)
		if !ok || classifyGeminiPart(p) != partKindThought {
			continue
		}
		if txt, _ := p["text"].(string); strings.TrimSpace(txt) != "" {
			return true
		}
	}
	return false
}

func canonicalCrossToolName(raw any) string {
	s, _ := raw.(string)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var buf strings.Builder
	buf.Grow(min(len(s), 64))
	for i := 0; i < len(s) && buf.Len() < 64; i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			buf.WriteByte(c)
		} else {
			buf.WriteByte('_')
		}
	}
	return buf.String()
}

type crossToolTurn struct {
	items         []obj
	toolCount     int
	hasText       bool
	textHash      digest
	toolNamesHash digest
	toolArgsHash  digest
	ok            bool
}

func buildCrossToolTurn(callItems []obj, names []string, rawText string) crossToolTurn {
	if len(callItems) == 0 {
		return crossToolTurn{}
	}
	sortCanonicalObjs(callItems)
	slices.Sort(names)
	trimmed := strings.TrimSpace(rawText)
	var txtHash digest
	hasText := trimmed != ""
	if hasText {
		txtHash = hash(trimmed)
	}
	return crossToolTurn{
		items:         callItems,
		toolCount:     len(callItems),
		hasText:       hasText,
		textHash:      txtHash,
		toolNamesHash: hash(names),
		toolArgsHash:  hash(callItems),
		ok:            true,
	}
}

func canonicalCrossToolItemsFromClaude(content any) crossToolTurn {
	blocks, ok := content.([]any)
	if !ok || len(blocks) == 0 {
		return crossToolTurn{}
	}
	var textParts strings.Builder
	var callItems []obj
	var names []string
	for _, raw := range blocks {
		b, ok := raw.(obj)
		if !ok {
			return crossToolTurn{}
		}
		switch b["type"] {
		case "thinking", "redacted_thinking":
			continue
		case "text":
			txt, okTxt := b["text"].(string)
			if !okTxt {
				return crossToolTurn{}
			}
			textParts.WriteString(txt)
		case "tool_use":
			name := canonicalCrossToolName(b["name"])
			if name == "" {
				return crossToolTurn{}
			}
			var args any = obj{}
			if rawIn, exists := b["input"]; !exists || rawIn == nil {
				args = obj{}
			} else if m, okObj := rawIn.(obj); okObj {
				args = canonicalJSONValue(m)
			} else {
				return crossToolTurn{}
			}
			names = append(names, name)
			callItems = append(callItems, obj{"k": "c", "n": name, "a": args})
		default:
			return crossToolTurn{}
		}
	}
	return buildCrossToolTurn(callItems, names, textParts.String())
}

func canonicalCrossToolItemsFromGemini(parts []any) crossToolTurn {
	if len(parts) == 0 {
		return crossToolTurn{}
	}
	var textParts strings.Builder
	var callItems []obj
	var names []string
	for _, raw := range parts {
		p, ok := raw.(obj)
		if !ok {
			return crossToolTurn{}
		}
		switch classifyGeminiPart(p) {
		case partKindThought, partKindSigOnly:
			continue
		case partKindText:
			txt, okTxt := p["text"].(string)
			if !okTxt {
				return crossToolTurn{}
			}
			textParts.WriteString(txt)
		case partKindFunctionCall:
			fc, _, _ := geminiPartFunctionCall(p)
			name := canonicalCrossToolName(fc["name"])
			if name == "" {
				return crossToolTurn{}
			}
			var args any = obj{}
			if rawArgs, exists := fc["args"]; !exists || rawArgs == nil {
				args = obj{}
			} else if m, okObj := rawArgs.(obj); okObj {
				args = canonicalJSONValue(m)
			} else {
				return crossToolTurn{}
			}
			names = append(names, name)
			callItems = append(callItems, obj{"k": "c", "n": name, "a": args})
		default:
			return crossToolTurn{}
		}
	}
	return buildCrossToolTurn(callItems, names, textParts.String())
}

func computeCrossTurnKeys(callerKey, prevCrossSeq digest, items []obj) (nextCrossSeq, crossTurn digest) {
	if callerKey == (digest{}) || len(items) == 0 {
		return prevCrossSeq, digest{}
	}
	base := prevCrossSeq
	if base == (digest{}) {
		base = callerKey
	}
	nextCrossSeq = hash([]any{"xchan-seq-v1", base, items})
	crossTurn = hash([]any{"xchan-turn-v1", callerKey, items})
	return nextCrossSeq, crossTurn
}

func extractThoughtsFromRaw(targetFormat string, raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	if targetFormat == targetFormatGemini {
		var st geminiSavedTurn
		if !decode(raw, &st) {
			return nil
		}
		var out []string
		for _, t := range st.LeadingThoughts {
			if txt, ok := t["text"].(string); ok && strings.TrimSpace(txt) != "" {
				out = append(out, txt)
			}
		}
		return out
	}
	var blocks []any
	if !decode(raw, &blocks) {
		return nil
	}
	var out []string
	for _, rawB := range blocks {
		if b, ok := rawB.(obj); ok && b["type"] == "thinking" {
			if txt, ok := b["thinking"].(string); ok && strings.TrimSpace(txt) != "" {
				out = append(out, txt)
			}
		}
	}
	return out
}

// scrubForeignClaudeLocked removes thinking blocks whose signature belongs to
// another protocol/credential/model or carries a Gemini sentinel/carrier marker.
func scrubForeignClaudeLocked(body obj, authID, model, fallbackMode string, now time.Time) bool {
	scrubbed, unwrapped := scrubForeignClaudeForTargetLocked(body, authID, model, "", fallbackMode, now)
	return scrubbed || unwrapped
}

// scrubForeignClaudeForTargetLocked scrubs foreign/revoked (and in strict mode on
// Gemini-backed relays, unproven) thinking blocks on Claude-format requests, and
// unwraps same-pool CPA Gemini Responses carriers to their bare real signature.
// On Gemini-backed Claude relays, a single clean leading bypass sentinel on a tool_use
// turn is preserved in place so repeated passes stay idempotent; on native Claude
// targets, Gemini sentinels are always stripped.
func scrubForeignClaudeForTargetLocked(body obj, authID, model, requestedModel, fallbackMode string, now time.Time) (scrubbed bool, unwrapped bool) {
	allowUnwrap := hasSharedPoolLocked(authID, model, requestedModel)
	if (fallbackMode == fallbackModeOff && !allowUnwrap) || body == nil {
		return false, false
	}
	msgs, ok := body["messages"].([]any)
	if !ok {
		return false, false
	}
	geminiBacked := isGeminiBackedClaudeTarget(model, requestedModel)
	nextMsgs := make([]any, 0, len(msgs))
	for _, rawMsg := range msgs {
		m, ok := rawMsg.(obj)
		if !ok || m["role"] != "assistant" {
			nextMsgs = append(nextMsgs, rawMsg)
			continue
		}
		blocks, ok := m["content"].([]any)
		if !ok || len(blocks) == 0 {
			nextMsgs = append(nextMsgs, rawMsg)
			continue
		}
		hasToolUse := geminiBacked && claudeBlocksHaveToolUse(blocks)
		seenNonThinking := false
		keptLeadingSentinel := false
		filtered := make([]any, 0, len(blocks))
		turnChanged := false
		turnScrubbed := false
		turnUnwrapped := false
		for _, rawBlock := range blocks {
			b, ok := rawBlock.(obj)
			if !ok {
				seenNonThinking = true
				filtered = append(filtered, rawBlock)
				continue
			}
			bType, _ := b["type"].(string)
			if bType == "thinking" {
				sig, _ := b["signature"].(string)
				trimmedSig := strings.TrimSpace(sig)
				if innerSig, isCarrier := extractCPAResponsesCarrierSig(trimmedSig); isCarrier {
					cls := classifySigForTargetLocked(innerSig, authID, targetFormatClaude, model, requestedModel, now)
					if allowUnwrap && cls == sigClassLocal && isAdmissibleGeminiReplaySig(innerSig) {
						if bare := normalizeSigPayload(innerSig); bare != "" {
							bc := maps.Clone(b)
							bc["signature"] = bare
							if txt, _ := bc["thinking"].(string); strings.TrimSpace(txt) == "" {
								bc["thinking"] = claudeGeminiBypassThinkingText
							}
							filtered = append(filtered, bc)
							turnChanged = true
							turnUnwrapped = true
							continue
						}
					}
					if fallbackMode != fallbackModeOff {
						turnChanged = true
						turnScrubbed = true
						if geminiBacked && hasToolUse {
							if txt, _ := b["thinking"].(string); strings.TrimSpace(txt) != "" {
								bc := maps.Clone(b)
								bc["signature"] = ""
								filtered = append(filtered, bc)
							}
						}
						continue
					}
					filtered = append(filtered, rawBlock)
					continue
				}
				if fallbackMode == fallbackModeOff {
					filtered = append(filtered, rawBlock)
					continue
				}
				scrub := false
				if strings.HasPrefix(trimmedSig, cpaGeminiRespCarrierPfx) || strings.HasPrefix(trimmedSig, cpaGeminiCarrierPfx) {
					scrub = true
				} else {
					cls := classifySigForTargetLocked(sig, authID, targetFormatClaude, model, requestedModel, now)
					switch cls {
					case sigClassKnownForeign, sigClassExplicitForeign:
						scrub = true
					case sigClassSentinel:
						if geminiBacked && hasToolUse && !seenNonThinking && !keptLeadingSentinel {
							keptLeadingSentinel = true
						} else {
							scrub = true
						}
					case sigClassUnknown:
						if geminiBacked && fallbackMode == fallbackModeStrict && trimmedSig != "" {
							scrub = true
						}
					}
				}
				if scrub {
					turnChanged = true
					turnScrubbed = true
					if geminiBacked && hasToolUse {
						if txt, _ := b["thinking"].(string); strings.TrimSpace(txt) != "" {
							bc := maps.Clone(b)
							bc["signature"] = ""
							filtered = append(filtered, bc)
						}
					}
					continue
				}
			} else if bType != "redacted_thinking" {
				seenNonThinking = true
			}
			filtered = append(filtered, rawBlock)
		}
		if !turnChanged {
			nextMsgs = append(nextMsgs, rawMsg)
			continue
		}
		if turnScrubbed {
			scrubbed = true
		}
		if turnUnwrapped {
			unwrapped = true
		}
		if len(filtered) == 0 {
			continue
		}
		m["content"] = filtered
		nextMsgs = append(nextMsgs, m)
	}
	if !scrubbed && !unwrapped {
		return false, false
	}
	if len(nextMsgs) == 0 {
		// Never fail-open with original poisoned signatures when every turn was foreign-only.
		nextMsgs = []any{obj{"role": "assistant", "content": []any{obj{"type": "text", "text": ""}}}}
	}
	body["messages"] = nextMsgs
	return scrubbed, unwrapped
}

// applyClaudeGeminiFallback ensures every assistant tool_use turn sent to a Gemini-backed
// Anthropic relay carries a valid thinking signature or a leading Gemini bypass sentinel
// ("skip_thought_signature_validator") when cache lookup misses (e.g. after cross-channel
// GEMINI -> CLAUDE failover) or after foreign/revoked signature scrubbing, while preserving
// any request-carried or cross-channel cached thinking text. Native Claude models (claude-*)
// are never touched.
func applyClaudeGeminiFallback(body obj, model, requestedModel, fallbackMode string, crossThoughts map[int]string) bool {
	if fallbackMode == fallbackModeOff || body == nil || !isGeminiBackedClaudeTarget(model, requestedModel) {
		return false
	}
	msgs, ok := body["messages"].([]any)
	if !ok {
		return false
	}
	changed := false
	for msgIdx, rawMsg := range msgs {
		m, ok := rawMsg.(obj)
		if !ok || m["role"] != "assistant" {
			continue
		}
		blocks, ok := m["content"].([]any)
		if !ok || len(blocks) == 0 || !claudeBlocksHaveToolUse(blocks) {
			continue
		}
		hasRealSignedThinking := false
		hasUnsignedThinking := false
		sentinelCount := 0
		leadingCleanSentinel := false
		var placeholderTexts []string
		for idx, rawBlock := range blocks {
			b, ok := rawBlock.(obj)
			if !ok {
				continue
			}
			switch b["type"] {
			case "redacted_thinking":
				hasRealSignedThinking = true
			case "thinking":
				sig, _ := b["signature"].(string)
				trimmedSig := strings.TrimSpace(sig)
				if trimmedSig == "" {
					hasUnsignedThinking = true
					if txt, _ := b["thinking"].(string); strings.TrimSpace(txt) != "" {
						placeholderTexts = append(placeholderTexts, txt)
					}
				} else if isGeminiBypassSentinel(trimmedSig) {
					sentinelCount++
					if idx == 0 {
						leadingCleanSentinel = true
					}
					if txt, _ := b["thinking"].(string); strings.TrimSpace(txt) != "" {
						placeholderTexts = append(placeholderTexts, txt)
					}
				} else {
					hasRealSignedThinking = true
				}
			}
		}
		if hasRealSignedThinking {
			continue
		}
		// Already carries a single leading bypass sentinel and no unsigned fragments to fold:
		// ensure thinking text is non-empty (so upstream Claude->Gemini relays never serialize
		// a bare {"thought":true} Part rejected by Vertex AI), and upgrade placeholder text if
		// cross-channel cache recovered the real thought; otherwise stay strictly idempotent.
		if !hasUnsignedThinking && sentinelCount == 1 && leadingCleanSentinel {
			b0, _ := blocks[0].(obj)
			curText, _ := b0["thinking"].(string)
			trimmedCur := strings.TrimSpace(curText)
			recovered := ""
			if crossThoughts != nil {
				recovered = strings.TrimSpace(crossThoughts[msgIdx])
			}
			var nextText string
			switch {
			case trimmedCur == "" && recovered != "":
				nextText = crossThoughts[msgIdx]
			case trimmedCur == "":
				nextText = claudeGeminiBypassThinkingText
			case trimmedCur == claudeGeminiBypassThinkingText && recovered != "" && recovered != claudeGeminiBypassThinkingText:
				nextText = crossThoughts[msgIdx]
			}
			if nextText != "" {
				bc := maps.Clone(b0)
				bc["thinking"] = nextText
				bc["signature"] = geminiBypassSentinel
				nextBlocks := slices.Clone(blocks)
				nextBlocks[0] = bc
				m["content"] = nextBlocks
				changed = true
			}
			continue
		}
		if hasUnsignedThinking || sentinelCount > 0 {
			joinedText := strings.Join(placeholderTexts, "\n\n")
			if strings.TrimSpace(joinedText) == "" && crossThoughts != nil {
				joinedText = crossThoughts[msgIdx]
			}
			if strings.TrimSpace(joinedText) == "" {
				joinedText = claudeGeminiBypassThinkingText
			}
			rebuilt := make([]any, 0, len(blocks))
			rebuilt = append(rebuilt, obj{
				"type":      "thinking",
				"thinking":  joinedText,
				"signature": geminiBypassSentinel,
			})
			for _, rawBlock := range blocks {
				if b, ok := rawBlock.(obj); ok && isPlaceholderClaudeThinkingBlock(b) {
					continue
				}
				rebuilt = append(rebuilt, rawBlock)
			}
			m["content"] = rebuilt
			changed = true
			continue
		}
		thoughtText := ""
		if crossThoughts != nil {
			thoughtText = crossThoughts[msgIdx]
		}
		if strings.TrimSpace(thoughtText) == "" {
			thoughtText = claudeGeminiBypassThinkingText
		}
		sentinelBlock := obj{
			"type":      "thinking",
			"thinking":  thoughtText,
			"signature": geminiBypassSentinel,
		}
		nextBlocks := make([]any, 0, 1+len(blocks))
		nextBlocks = append(nextBlocks, sentinelBlock)
		nextBlocks = append(nextBlocks, blocks...)
		m["content"] = nextBlocks
		changed = true
	}
	return changed
}

// scrubForeignClaudeForGeminiLocked is a tool-less/overload safety net when a Claude
// client switches to a Gemini/Vertex channel.
func scrubForeignClaudeForGeminiLocked(body obj, authID, model, requestedModel, fallbackMode string, now time.Time) bool {
	if fallbackMode == fallbackModeOff || body == nil {
		return false
	}
	msgs, ok := body["messages"].([]any)
	if !ok {
		return false
	}
	changed := false
	nextMsgs := make([]any, 0, len(msgs))
	for _, rawMsg := range msgs {
		m, ok := rawMsg.(obj)
		if !ok || m["role"] != "assistant" {
			nextMsgs = append(nextMsgs, rawMsg)
			continue
		}
		blocks, ok := m["content"].([]any)
		if !ok || len(blocks) == 0 {
			nextMsgs = append(nextMsgs, rawMsg)
			continue
		}
		filtered := make([]any, 0, len(blocks))
		turnChanged := false
		for _, rawBlock := range blocks {
			b, ok := rawBlock.(obj)
			if !ok {
				filtered = append(filtered, rawBlock)
				continue
			}
			if b["type"] == "thinking" {
				sig, _ := b["signature"].(string)
				cls := classifySigForTargetLocked(sig, authID, targetFormatGemini, model, requestedModel, now)
				scrub := cls == sigClassKnownForeign || cls == sigClassExplicitForeign ||
					(fallbackMode == fallbackModeStrict && cls == sigClassUnknown)
				if scrub {
					turnChanged = true
					continue
				}
			}
			filtered = append(filtered, rawBlock)
		}
		if !turnChanged {
			nextMsgs = append(nextMsgs, rawMsg)
			continue
		}
		changed = true
		if len(filtered) == 0 {
			continue
		}
		m["content"] = filtered
		nextMsgs = append(nextMsgs, m)
	}
	if !changed {
		return false
	}
	if len(nextMsgs) == 0 {
		nextMsgs = []any{obj{"role": "assistant", "content": []any{obj{"type": "text", "text": ""}}}}
	}
	body["messages"] = nextMsgs
	return true
}

// scrubForeignGeminiForClaudeLocked is the symmetric tool-less/overload safety net when a
// Gemini client switches to a Claude channel.
func scrubForeignGeminiForClaudeLocked(body obj, authID, model, requestedModel, fallbackMode string, now time.Time) bool {
	if fallbackMode == fallbackModeOff || body == nil {
		return false
	}
	contents, ok := body["contents"].([]any)
	if !ok {
		return false
	}
	changed := false
	nextContents := make([]any, 0, len(contents))
	for _, rawContent := range contents {
		c, ok := rawContent.(obj)
		if !ok || !isGeminiModelRole(c["role"]) {
			nextContents = append(nextContents, rawContent)
			continue
		}
		parts, ok := c["parts"].([]any)
		if !ok || len(parts) == 0 {
			nextContents = append(nextContents, rawContent)
			continue
		}
		filtered := make([]any, 0, len(parts))
		turnChanged := false
		for _, rawPart := range parts {
			p, ok := rawPart.(obj)
			if !ok {
				filtered = append(filtered, rawPart)
				continue
			}
			kind := classifyGeminiPart(p)
			sig, hasSig := geminiPartSig(p)
			if !hasSig {
				filtered = append(filtered, rawPart)
				continue
			}
			cls := classifySigForTargetLocked(sig, authID, targetFormatClaude, model, requestedModel, now)
			if cls == sigClassKnownForeign || cls == sigClassExplicitForeign || cls == sigClassSentinel {
				turnChanged = true
				if kind == partKindSigOnly {
					continue
				}
				if kind == partKindThought {
					if txt, _ := p["text"].(string); strings.TrimSpace(txt) == "" {
						continue
					}
				}
				pc := maps.Clone(p)
				deleteGeminiPartSig(pc)
				filtered = append(filtered, pc)
				continue
			}
			filtered = append(filtered, rawPart)
		}
		if !turnChanged {
			nextContents = append(nextContents, rawContent)
			continue
		}
		changed = true
		if len(filtered) == 0 {
			continue
		}
		c["parts"] = filtered
		nextContents = append(nextContents, c)
	}
	if !changed {
		return false
	}
	if len(nextContents) == 0 {
		nextContents = []any{obj{"role": "model", "parts": []any{obj{"text": ""}}}}
	}
	body["contents"] = nextContents
	return true
}

// --- Unified Gemini Part classifier (P0-02) ---

type geminiPartKind uint8

const (
	partKindUnknown geminiPartKind = iota
	partKindFunctionCall
	partKindFunctionResponse
	partKindStructured
	partKindThought
	partKindSigOnly
	partKindText
)

func geminiPartSig(part obj) (string, bool) {
	if s, ok := part["thoughtSignature"].(string); ok && strings.TrimSpace(s) != "" {
		return s, true
	}
	if s, ok := part["thought_signature"].(string); ok && strings.TrimSpace(s) != "" {
		return s, true
	}
	return "", false
}

func deleteGeminiPartSig(part obj) bool {
	_, h1 := part["thoughtSignature"]
	_, h2 := part["thought_signature"]
	if !h1 && !h2 {
		return false
	}
	delete(part, "thoughtSignature")
	delete(part, "thought_signature")
	return true
}

func setGeminiPartSig(part obj, sig string) bool {
	cur, hasCamel := part["thoughtSignature"].(string)
	_, hasSnake := part["thought_signature"]
	if hasCamel && cur == sig && !hasSnake {
		return false
	}
	delete(part, "thought_signature")
	part["thoughtSignature"] = sig
	return true
}

func geminiPartIsThoughtFlag(part obj) bool {
	b, _ := part["thought"].(bool)
	return b
}

func geminiPartFunctionCall(part obj) (obj, string, bool) {
	if fc, ok := part["functionCall"].(obj); ok && fc != nil {
		return fc, "functionCall", true
	}
	if fc, ok := part["function_call"].(obj); ok && fc != nil {
		return fc, "function_call", true
	}
	return nil, "", false
}

func geminiPartFunctionResponse(part obj) (obj, bool) {
	if fr, ok := part["functionResponse"].(obj); ok && fr != nil {
		return fr, true
	}
	if fr, ok := part["function_response"].(obj); ok && fr != nil {
		return fr, true
	}
	return nil, false
}

// classifyGeminiPart establishes a strict priority order so structured parts
// (especially functionCall) are NEVER misclassified as droppable thoughts even
// if a hybrid payload sets thought:true on them.
func classifyGeminiPart(part obj) geminiPartKind {
	if part == nil {
		return partKindUnknown
	}
	if _, _, ok := geminiPartFunctionCall(part); ok {
		return partKindFunctionCall
	}
	if _, ok := geminiPartFunctionResponse(part); ok {
		return partKindFunctionResponse
	}
	hasText := false
	textVal := ""
	hasSig := false
	onlyThoughtKeys := true
	for k, v := range part {
		switch k {
		case "thought":
			// flag checked below
		case "thoughtSignature", "thought_signature":
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				hasSig = true
			}
		case "text":
			s, ok := v.(string)
			if !ok {
				onlyThoughtKeys = false
				continue
			}
			hasText = true
			textVal = s
		default:
			onlyThoughtKeys = false
		}
	}
	if !onlyThoughtKeys {
		return partKindStructured
	}
	if geminiPartIsThoughtFlag(part) {
		return partKindThought
	}
	if hasSig && (!hasText || textVal == "") {
		return partKindSigOnly
	}
	if hasText {
		return partKindText
	}
	return partKindUnknown
}

func isGeminiModelRole(role any) bool {
	s, _ := role.(string)
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "model" || s == "assistant"
}

func isGeminiToolResponseRole(role any) bool {
	if role == nil {
		return true
	}
	s, ok := role.(string)
	if !ok {
		return false
	}
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "" || s == "user" || s == "function"
}

func stableGeminiSystem(body obj) any {
	if sys, ok := body["systemInstruction"]; ok && sys != nil {
		return sys
	}
	if sys, ok := body["system_instruction"]; ok && sys != nil {
		return sys
	}
	return nil
}

func stableGeminiTools(body obj) any {
	tools, ok := body["tools"].([]any)
	if !ok {
		return body["tools"]
	}
	out := make([]any, 0, len(tools))
	for _, raw := range tools {
		t, ok := raw.(obj)
		if !ok {
			out = append(out, raw)
			continue
		}
		c := maps.Clone(t)
		if decls, ok := c["function_declarations"]; ok {
			if _, hasCamel := c["functionDeclarations"]; !hasCamel {
				c["functionDeclarations"] = decls
			}
			delete(c, "function_declarations")
		}
		out = append(out, c)
	}
	return out
}

// stableGeminiParts strips pure thought parts, signature-only carriers, signatures,
// and volatile call IDs so exact-prefix and history-chained turn keys stay invariant
// across translator round-trips, while NEVER dropping functionCall or structured parts.
func stableGeminiParts(parts []any) []any {
	out := make([]any, 0, len(parts))
	var textBuf strings.Builder
	hasTextBuf := false
	flushText := func() {
		if !hasTextBuf {
			return
		}
		txt := textBuf.String()
		textBuf.Reset()
		hasTextBuf = false
		if strings.TrimSpace(txt) != "" {
			out = append(out, obj{"text": txt})
		}
	}
	for _, raw := range parts {
		p, ok := raw.(obj)
		if !ok {
			flushText()
			out = append(out, raw)
			continue
		}
		kind := classifyGeminiPart(p)
		if kind == partKindThought || kind == partKindSigOnly {
			continue
		}
		c := maps.Clone(p)
		delete(c, "thoughtSignature")
		delete(c, "thought_signature")
		if kind == partKindFunctionCall {
			fc, key, _ := geminiPartFunctionCall(c)
			fcClone := maps.Clone(fc)
			delete(fcClone, "id")
			if fcClone["args"] == nil {
				fcClone["args"] = obj{}
			} else {
				fcClone["args"] = canonicalJSONValue(fcClone["args"])
			}
			delete(c, key)
			c["functionCall"] = fcClone
		} else if kind == partKindFunctionResponse {
			fr, _ := geminiPartFunctionResponse(c)
			frClone := maps.Clone(fr)
			delete(frClone, "id")
			delete(c, "function_response")
			c["functionResponse"] = frClone
		} else if kind == partKindText {
			delete(c, "thought")
		}
		if len(c) == 1 {
			if txt, ok := c["text"].(string); ok {
				textBuf.WriteString(txt)
				hasTextBuf = true
				continue
			}
		}
		flushText()
		out = append(out, c)
	}
	flushText()
	// Sort contiguous parallel functionCall runs so clients/translators that reorder
	// parallel calls within a turn still hit exact-prefix and byTurn replay caches.
	for i := 0; i < len(out); {
		m, ok := out[i].(obj)
		if !ok || m["functionCall"] == nil {
			i++
			continue
		}
		j := i + 1
		for j < len(out) {
			mj, okJ := out[j].(obj)
			if !okJ || mj["functionCall"] == nil {
				break
			}
			j++
		}
		if j-i > 1 {
			sortCanonicalAnys(out[i:j])
		}
		i = j
	}
	return out
}

type geminiSavedTurn struct {
	LeadingThoughts []obj  `json:"leading_thoughts,omitempty"`
	FirstFuncSig    string `json:"first_func_sig,omitempty"`
	TrailingTextSig string `json:"trailing_text_sig,omitempty"`
	HasFunctionCall bool   `json:"has_function_call,omitempty"`
}

func (g geminiSavedTurn) hasSignature() bool {
	if isAdmissibleGeminiReplaySig(g.FirstFuncSig) || isAdmissibleGeminiReplaySig(g.TrailingTextSig) {
		return true
	}
	for _, t := range g.LeadingThoughts {
		if sig, ok := geminiPartSig(t); ok && isAdmissibleGeminiReplaySig(sig) {
			return true
		}
	}
	return false
}

// validForReplay enforces the full restore invariant (P1-F03): at least one
// admissible signature exists AND every signature present across FirstFuncSig,
// TrailingTextSig, and LeadingThoughts is admissible (with no malformed non-string fields).
func (g geminiSavedTurn) validForReplay() bool {
	found := false
	for _, sig := range []string{g.FirstFuncSig, g.TrailingTextSig} {
		if sig == "" {
			continue
		}
		if !isAdmissibleGeminiReplaySig(sig) {
			return false
		}
		found = true
	}
	for _, t := range g.LeadingThoughts {
		for _, k := range []string{"thoughtSignature", "thought_signature"} {
			rawVal, exists := t[k]
			if !exists {
				continue
			}
			s, ok := rawVal.(string)
			if !ok || !isAdmissibleGeminiReplaySig(s) {
				return false
			}
			found = true
		}
	}
	return found
}

// geminiPartsHasSingleCallGroup verifies that parts contain at most one contiguous
// functionCall group under CPA's call-group reset rules (symmetric with capture, P1-F02).
func geminiPartsHasSingleCallGroup(parts []any) bool {
	firstFunctionCallSeen := false
	callGroups := 0
	for _, raw := range parts {
		p, ok := raw.(obj)
		if !ok {
			firstFunctionCallSeen = false
			continue
		}
		kind := classifyGeminiPart(p)
		switch kind {
		case partKindThought, partKindSigOnly:
			// Does not split call groups.
		case partKindFunctionCall:
			if !firstFunctionCallSeen {
				firstFunctionCallSeen = true
				callGroups++
				if callGroups > 1 {
					return false
				}
			}
		default:
			// Any non-thought visible part (including whitespace-only text) resets the call group.
			firstFunctionCallSeen = false
		}
	}
	return true
}

func (g geminiSavedTurn) signatures() []string {
	var out []string
	for _, t := range g.LeadingThoughts {
		if sig, ok := geminiPartSig(t); ok {
			out = append(out, sig)
		}
	}
	if g.FirstFuncSig != "" {
		out = append(out, g.FirstFuncSig)
	}
	if g.TrailingTextSig != "" {
		out = append(out, g.TrailingTextSig)
	}
	return out
}

// geminiTurnComplete verifies functionCall <-> functionResponse symmetry,
// including strict ID symmetry: either both sides omit IDs (matched by name+count),
// or every call and response provides a unique one-to-one matching ID + name.
func geminiTurnComplete(modelParts, nextUserParts []any) bool {
	expectedByName := map[string]int{}
	callByID := map[string]string{}
	callCount := 0
	callIDCount := 0
	for _, raw := range modelParts {
		p, _ := raw.(obj)
		fc, _, ok := geminiPartFunctionCall(p)
		if !ok {
			continue
		}
		name, _ := fc["name"].(string)
		if strings.TrimSpace(name) == "" {
			return false
		}
		expectedByName[name]++
		callCount++
		if id, _ := fc["id"].(string); id != "" {
			if _, dup := callByID[id]; dup {
				return false
			}
			callByID[id] = name
			callIDCount++
		}
	}
	if callCount == 0 {
		return true
	}
	// Reject partially-ID'd model calls.
	if callIDCount > 0 && callIDCount != callCount {
		return false
	}
	matchedCount := 0
	respIDCount := 0
	remainingIDs := maps.Clone(callByID)
	seenRespIDs := map[string]bool{}
	for _, raw := range nextUserParts {
		p, _ := raw.(obj)
		fr, ok := geminiPartFunctionResponse(p)
		if !ok {
			continue
		}
		name, _ := fr["name"].(string)
		if expectedByName[name] <= 0 {
			return false
		}
		expectedByName[name]--
		matchedCount++
		if id, _ := fr["id"].(string); id != "" {
			if seenRespIDs[id] {
				return false
			}
			seenRespIDs[id] = true
			respIDCount++
			if callIDCount == 0 {
				// Response provided an ID when calls had none.
				return false
			}
			wantName, exists := remainingIDs[id]
			if !exists || wantName != name {
				return false
			}
			delete(remainingIDs, id)
		}
	}
	if matchedCount != callCount {
		return false
	}
	if callIDCount > 0 {
		return respIDCount == callCount && len(remainingIDs) == 0
	}
	return respIDCount == 0
}

type geminiReplayCandidate struct {
	msgIdx          int
	prefix          digest
	turnKey         digest
	crossSeqKey     digest
	crossTurnKey    digest
	hasText         bool
	textHash        digest
	hasFunctionCall bool
	canByTurn       bool
	canReplay       bool
}

type geminiReplayPlan struct {
	callerKey   digest
	scope       digest
	prefix      digest
	historyHash digest
	crossSeq    digest
	candidates  []geminiReplayCandidate
	contents    []any
	valid       bool
}

func prepareGeminiReplay(body obj, callerKey, exactScope, turnScope digest) geminiReplayPlan {
	contents, ok := body["contents"].([]any)
	if !ok {
		return geminiReplayPlan{}
	}
	prefix := hash([]any{exactScope, stableGeminiSystem(body), stableGeminiTools(body)})
	// historyHash chains the FULL canonical conversation history (without systemInstruction/tools)
	// so byTurn survives system/tools drift within the SAME conversation while remaining
	// strictly isolated across any different conversation history (P0-R01).
	historyHash := turnScope
	crossSeq := callerKey
	var cands []geminiReplayCandidate

	for i, raw := range contents {
		c, ok := raw.(obj)
		if !ok {
			return geminiReplayPlan{}
		}
		parts, _ := c["parts"].([]any)
		stableParts := stableGeminiParts(parts)
		isModel := isGeminiModelRole(c["role"])
		roleNorm := "user"
		if isModel {
			roleNorm = "model"
		}
		keyTurn := obj{"role": roleNorm, "parts": stableParts}
		prefix = hash([]any{prefix, keyTurn})
		historyHash = hash([]any{historyHash, keyTurn})

		if !isModel {
			continue
		}

		// Record EVERY model turn (including trailing or thought-only turns) so fallback
		// scrubbing never misses any turn, while gating cache replay appropriately (P1-03).
		hasFC := false
		for _, rawPart := range parts {
			if p, ok := rawPart.(obj); ok {
				if classifyGeminiPart(p) == partKindFunctionCall {
					hasFC = true
					break
				}
			}
		}
		var cSeq, cTurn, cTextHash digest
		var cHasText bool
		if hasFC {
			if ct := canonicalCrossToolItemsFromGemini(parts); ct.ok {
				crossSeq, cTurn = computeCrossTurnKeys(callerKey, crossSeq, ct.items)
				cSeq = crossSeq
				cHasText = ct.hasText
				cTextHash = ct.textHash
			}
		}
		canReplay := i+1 < len(contents) && len(stableParts) > 0
		// P0-R01: Disallow byTurn for plain-text turns; chain tool byTurn over FULL historyHash.
		canByTurn := canReplay && hasFC
		var turnKey digest
		if canByTurn {
			turnKey = historyHash
		}
		cands = append(cands, geminiReplayCandidate{
			msgIdx:          i,
			prefix:          prefix,
			turnKey:         turnKey,
			crossSeqKey:     cSeq,
			crossTurnKey:    cTurn,
			hasText:         cHasText,
			textHash:        cTextHash,
			hasFunctionCall: hasFC,
			canByTurn:       canByTurn,
			canReplay:       canReplay,
		})
	}
	return geminiReplayPlan{
		callerKey:   callerKey,
		scope:       turnScope,
		prefix:      prefix,
		historyHash: historyHash,
		crossSeq:    crossSeq,
		candidates:  cands,
		contents:    contents,
		valid:       true,
	}
}

type geminiTurnPatch struct {
	msgIdx      int
	restored    []byte
	scrubbed    []any
	scrubDrop   bool
	scrubActive bool
}

func firstGeminiFuncSig(parts []any) (string, bool) {
	for _, raw := range parts {
		p, _ := raw.(obj)
		if classifyGeminiPart(p) == partKindFunctionCall {
			return geminiPartSig(p)
		}
	}
	return "", false
}

// buildGeminiFallbackPartsLocked scrubs foreign/unproven signatures and enforces
// CPA-aligned Gemini call-group bypass sentinel invariants for a single model turn.
// Returns (parts, changed, dropTurn).
func buildGeminiFallbackPartsLocked(parts []any, authID, model, fallbackMode string, now time.Time) ([]any, bool, bool) {
	return buildGeminiFallbackPartsForTargetLocked(parts, authID, model, "", fallbackMode, now)
}

func buildGeminiFallbackPartsForTargetLocked(parts []any, authID, model, requestedModel, fallbackMode string, now time.Time) ([]any, bool, bool) {
	if fallbackMode == fallbackModeOff || len(parts) == 0 {
		return nil, false, false
	}
	out := make([]any, 0, len(parts))
	changed := false
	firstFunctionCallSeen := false
	for _, raw := range parts {
		p, ok := raw.(obj)
		if !ok {
			out = append(out, raw)
			continue
		}
		kind := classifyGeminiPart(p)
		pc := maps.Clone(p)
		sig, hasSig := geminiPartSig(pc)

		isFC := kind == partKindFunctionCall
		isFirstFC := isFC && !firstFunctionCallSeen
		if isFC {
			firstFunctionCallSeen = true
		} else if kind != partKindThought && kind != partKindSigOnly {
			// Match CPA gemini_sanitize.go L237-239: non-thought visible part resets call group.
			firstFunctionCallSeen = false
		}

		scrubSig := false
		if hasSig {
			cls := classifySigForTargetLocked(sig, authID, targetFormatGemini, model, requestedModel, now)
			switch cls {
			case sigClassLocal:
				// Verified native signature for this credential, protocol, and model.
			case sigClassSentinel:
				if !isFirstFC {
					scrubSig = true
				}
			case sigClassKnownForeign, sigClassExplicitForeign:
				scrubSig = true
			case sigClassUnknown:
				if fallbackMode == fallbackModeStrict {
					scrubSig = true
				}
			}
		}

		if kind == partKindSigOnly && scrubSig {
			changed = true
			continue
		}
		if kind == partKindThought {
			txt, _ := pc["text"].(string)
			if (scrubSig || !hasSig) && strings.TrimSpace(txt) == "" {
				changed = true
				continue
			}
			if scrubSig {
				if deleteGeminiPartSig(pc) {
					changed = true
				}
				out = append(out, pc)
				continue
			}
		}
		if isFC {
			if isFirstFC {
				if scrubSig || !hasSig {
					if setGeminiPartSig(pc, geminiBypassSentinel) {
						changed = true
					}
				}
			} else {
				// Sibling parallel functionCalls must never carry a scrubbed or bypass signature.
				if scrubSig || (hasSig && isGeminiBypassSentinel(sig)) {
					if deleteGeminiPartSig(pc) {
						changed = true
					}
				}
			}
			out = append(out, pc)
			continue
		}
		if scrubSig {
			if deleteGeminiPartSig(pc) {
				changed = true
			}
		}
		out = append(out, pc)
	}
	if !changed {
		return nil, false, false
	}
	if len(out) == 0 {
		return nil, true, true
	}
	return out, true, false
}

// buildGeminiPureScrubPatchesLocked generates fallback-only scrub patches for every
// model turn under the given policy (used for hot-reload safety and oversize-restore fallback).
func buildGeminiPureScrubPatchesLocked(contents []any, authID, model, requestedModel, fallbackMode string, now time.Time) []geminiTurnPatch {
	if fallbackMode == fallbackModeOff || len(contents) == 0 {
		return nil
	}
	var patches []geminiTurnPatch
	for i, raw := range contents {
		c, ok := raw.(obj)
		if !ok || !isGeminiModelRole(c["role"]) {
			continue
		}
		parts, _ := c["parts"].([]any)
		if fbParts, changed, dropTurn := buildGeminiFallbackPartsForTargetLocked(parts, authID, model, requestedModel, fallbackMode, now); changed {
			patches = append(patches, geminiTurnPatch{
				msgIdx:      i,
				scrubbed:    fbParts,
				scrubDrop:   dropTurn,
				scrubActive: true,
			})
		}
	}
	return patches
}

func lookupGeminiMatchesLocked(requestID, authID, model, requestedModel, fallbackMode string, plan geminiReplayPlan, now time.Time, recordMetrics bool) (patches []geminiTurnPatch, miss bool, restoredAny bool, fallbackAny bool) {
	fallbackBlocked := isFallbackBlockedLocked(plan.callerKey, now)
	allowSharedPool := hasSharedPoolLocked(authID, model, requestedModel)
	var turnFreq map[digest]int
	var crossTurnFreq map[digest]int
	if len(plan.candidates) > 1 {
		if !fallbackBlocked {
			turnFreq = make(map[digest]int, len(plan.candidates))
		}
		crossTurnFreq = make(map[digest]int, len(plan.candidates))
		for _, c := range plan.candidates {
			if turnFreq != nil && c.canByTurn {
				turnFreq[c.turnKey]++
			}
			if c.hasFunctionCall && c.crossTurnKey != (digest{}) {
				crossTurnFreq[c.crossTurnKey]++
			}
		}
	}
	restoredBytes := 0
	tracedHit := false
	tracedTurnHit := false
	tracedPoolHit := false

	for _, cand := range plan.candidates {
		cObj, _ := plan.contents[cand.msgIdx].(obj)
		parts, _ := cObj["parts"].([]any)

		// Stage 1 (P1-R01): Always compute fallback scrubbing independently so untrusted
		// signatures (including on structured/text parts) NEVER bypass scrubbing on cache hit.
		fbParts, fbChanged, fbDrop := buildGeminiFallbackPartsForTargetLocked(parts, authID, model, requestedModel, fallbackMode, now)

		// Stage 2: Check whether this turn already carries a proven-local tool signature.
		// P0-R01: Never overwrite a proven-local signature on EITHER exact or byTurn lookup.
		hasLocalFirstSig := false
		if cand.hasFunctionCall {
			if firstSig, okSig := firstGeminiFuncSig(parts); okSig && classifySigForTargetLocked(firstSig, authID, targetFormatGemini, model, requestedModel, now) == sigClassLocal {
				hasLocalFirstSig = true
			}
		}

		var restoredRaw []byte
		if cand.canReplay && !hasLocalFirstSig {
			nextObj, _ := plan.contents[cand.msgIdx+1].(obj)
			nextParts, _ := nextObj["parts"].([]any)

			hitKey := cand.prefix
			hitEvent := "cache_hit"
			v, ok := saved[cand.prefix]
			if ok && !now.Before(v.expires) {
				deleteSavedLocked(cand.prefix)
				if recordMetrics {
					traceLocked(requestID, "cache_expired")
				}
				ok = false
			}
			if !ok && cand.canByTurn && !fallbackBlocked && turnFreq[cand.turnKey] <= 1 {
				if slot, hasTurn := byTurn[cand.turnKey]; hasTurn {
					if !now.Before(slot.expires) {
						delete(byTurn, cand.turnKey)
					} else if !slot.ambiguous && !slot.evicted {
						if fv, fok := saved[slot.prefixKey]; fok {
							if !now.Before(fv.expires) {
								deleteSavedLocked(slot.prefixKey)
								if recordMetrics {
									traceLocked(requestID, "cache_expired")
								}
							} else {
								v = fv
								hitKey = slot.prefixKey
								hitEvent = "cache_hit_turn"
								ok = true
							}
						} else {
							delete(byTurn, cand.turnKey)
						}
					}
				}
			}

			var candidateRaw []byte
			if ok && v.targetFormat == targetFormatGemini {
				candidateRaw = v.signed
			} else {
				ok = false
			}
			if !ok && cand.hasFunctionCall && allowSharedPool {
				if pv, pKey, pEvent, pOK, _, _ := lookupCrossEntryLocked(plan.callerKey, plan.scope, cand.crossSeqKey, cand.crossTurnKey, cand.hasText, cand.textHash, authID, targetFormatGemini, model, requestedModel, true, crossTurnFreq[cand.crossTurnKey] <= 1, fallbackBlocked, now); pOK {
					if convRaw, convOK := convertSavedEntryForTarget(pv, targetFormatGemini); convOK {
						v = pv
						hitKey = pKey
						hitEvent = pEvent
						candidateRaw = convRaw
						ok = true
					}
				}
			}

			if ok && cand.hasFunctionCall {
				if !isGeminiToolResponseRole(nextObj["role"]) || !geminiTurnComplete(parts, nextParts) {
					if recordMetrics {
						traceLocked(requestID, "result_mismatch")
					}
					ok = false
				}
			}

			if ok {
				if restoredBytes+len(candidateRaw) > maxRequestBytes {
					if recordMetrics {
						traceLocked(requestID, "ineligible_body_size")
					}
				} else {
					if recordMetrics {
						switch hitEvent {
						case "cache_hit_turn":
							if !tracedTurnHit {
								traceLocked(requestID, hitEvent)
								tracedTurnHit = true
							} else {
								eventCounts[hitEvent]++
							}
						case "cache_hit_pool":
							if !tracedPoolHit {
								traceLocked(requestID, hitEvent)
								tracedPoolHit = true
							} else {
								eventCounts[hitEvent]++
							}
						default:
							if !tracedHit {
								traceLocked(requestID, hitEvent)
								tracedHit = true
							} else {
								eventCounts[hitEvent]++
							}
						}
					}
					restoredBytes += len(candidateRaw)
					lruSeq++
					v.seq = lruSeq
					if limit.TTL > 0 {
						newExp := now.Add(limit.TTL)
						if newExp.After(v.expires) {
							v.expires = newExp
						}
						if slot, hasTurn := byTurn[v.turnKey]; hasTurn {
							if (!slot.ambiguous && !slot.evicted && slot.prefixKey == hitKey) || slot.ambiguous {
								if newExp.After(slot.expires) {
									slot.expires = newExp
									byTurn[v.turnKey] = slot
								}
							}
						}
						refreshCrossSlotExpiryLocked(byCrossSeq, v.crossSeqKey, hitKey, newExp)
						refreshCrossSlotExpiryLocked(byCrossTurn, v.crossTurnKey, hitKey, newExp)
						renewTargetFmt := v.targetFormat
						if renewTargetFmt == "" {
							renewTargetFmt = targetFormatGemini
						}
						renewSigOwnerDigestsLocked(v.sigDigests, v.authID, renewTargetFmt, v.model, now.Add(limit.effectiveProvenanceTTL()), now)
					}
					saved[hitKey] = v
					restoredRaw = candidateRaw
					restoredAny = true
				}
			} else if cand.hasFunctionCall {
				miss = true
				if fallbackMode != fallbackModeOff && !fbDrop && isGeminiToolResponseRole(nextObj["role"]) && geminiTurnComplete(parts, nextParts) {
					targetParts := parts
					if fbChanged && fbParts != nil {
						targetParts = fbParts
					}
					if !geminiPartsHaveNonEmptyThought(targetParts) {
						thoughts, tBytes := lookupCrossChannelThoughtsLocked(plan.callerKey, cand.crossSeqKey, cand.crossTurnKey, crossTurnFreq[cand.crossTurnKey] <= 1, now)
						if len(thoughts) > 0 && restoredBytes+tBytes <= maxRequestBytes {
							restoredBytes += tBytes
							withThoughts := make([]any, 0, len(thoughts)+len(targetParts))
							for _, txt := range thoughts {
								withThoughts = append(withThoughts, obj{"thought": true, "text": txt})
							}
							withThoughts = append(withThoughts, targetParts...)
							fbParts = withThoughts
							fbChanged = true
							fbDrop = false
						}
					}
				}
			}
		}

		if restoredRaw != nil || fbChanged {
			if restoredRaw == nil && fbChanged {
				fallbackAny = true
			}
			patches = append(patches, geminiTurnPatch{
				msgIdx:      cand.msgIdx,
				restored:    restoredRaw,
				scrubbed:    fbParts,
				scrubDrop:   fbDrop,
				scrubActive: fbChanged,
			})
		}
	}
	return patches, miss, restoredAny, fallbackAny
}

func applyGeminiPatches(body obj, contents []any, patches []geminiTurnPatch, allowRestore bool) (restored bool, fallback bool) {
	dropIndices := map[int]bool{}
	for _, patch := range patches {
		c, ok := contents[patch.msgIdx].(obj)
		if !ok {
			continue
		}
		if allowRestore && patch.restored != nil {
			var savedTurn geminiSavedTurn
			if decode(patch.restored, &savedTurn) && savedTurn.validForReplay() {
				// Start from scrubbed parts (when available) so foreign signatures on structured
				// or non-restored parts NEVER leak through a cache hit (P1-R01).
				baseParts, _ := c["parts"].([]any)
				if patch.scrubActive && !patch.scrubDrop && patch.scrubbed != nil {
					baseParts = patch.scrubbed
				}
				// P1-F02: Symmetric replay call-group check. If live parts have multiple disjoint
				// call groups (e.g. whitespace-text-separated FCs), do NOT restore; fall through
				// to pure fallback scrubbing so every call group keeps its bypass sentinel!
				if savedTurn.HasFunctionCall && !geminiPartsHasSingleCallGroup(baseParts) {
					// Fall through to pure fallback below.
				} else {
					nextParts := make([]any, 0, len(savedTurn.LeadingThoughts)+len(baseParts))
					for _, t := range savedTurn.LeadingThoughts {
						nextParts = append(nextParts, maps.Clone(t))
					}
					firstFunctionCallSeen := false
					firstGroupRestored := false
					lastTextIdx := -1
					for _, raw := range baseParts {
						p, ok := raw.(obj)
						if !ok {
							nextParts = append(nextParts, raw)
							continue
						}
						kind := classifyGeminiPart(p)
						if kind == partKindThought || kind == partKindSigOnly {
							continue
						}
						pc := maps.Clone(p)
						if kind == partKindFunctionCall {
							isFirstFC := !firstFunctionCallSeen
							firstFunctionCallSeen = true
							if isFirstFC && !firstGroupRestored && savedTurn.FirstFuncSig != "" {
								setGeminiPartSig(pc, savedTurn.FirstFuncSig)
								firstGroupRestored = true
							} else if savedTurn.FirstFuncSig != "" {
								deleteGeminiPartSig(pc)
							}
						} else {
							firstFunctionCallSeen = false
							if kind == partKindText {
								if savedTurn.TrailingTextSig != "" {
									deleteGeminiPartSig(pc)
								}
								lastTextIdx = len(nextParts)
							}
						}
						nextParts = append(nextParts, pc)
					}
					if savedTurn.TrailingTextSig != "" && lastTextIdx >= 0 {
						if tp, ok := nextParts[lastTextIdx].(obj); ok {
							setGeminiPartSig(tp, savedTurn.TrailingTextSig)
						}
					}
					c["parts"] = nextParts
					restored = true
					continue
				}
			}
			// If cache decode failed or layout was incompatible, fall through to scrubbed parts!
		}
		if patch.scrubActive {
			if patch.scrubDrop {
				dropIndices[patch.msgIdx] = true
			} else if patch.scrubbed != nil {
				c["parts"] = patch.scrubbed
			}
			fallback = true
		}
	}
	if len(dropIndices) > 0 {
		if len(dropIndices) < len(contents) {
			filtered := make([]any, 0, len(contents)-len(dropIndices))
			for i, c := range contents {
				if !dropIndices[i] {
					filtered = append(filtered, c)
				}
			}
			body["contents"] = filtered
		} else {
			// P1-R02: Never fail-open with poisoned turns if every turn in contents was dropped.
			body["contents"] = []any{obj{"role": "model", "parts": []any{obj{"text": ""}}}}
		}
	}
	return restored, fallback
}

// stripThoughtTextForSize removes non-essential thought text parts when a pure-scrubbed
// payload still slightly exceeds maxRequestBytes after sentinel injection (P1-F01).
func stripThoughtTextForSize(body obj) bool {
	contents, ok := body["contents"].([]any)
	if !ok {
		return false
	}
	shrunk := false
	for _, rawC := range contents {
		c, ok := rawC.(obj)
		if !ok || !isGeminiModelRole(c["role"]) {
			continue
		}
		parts, ok := c["parts"].([]any)
		if !ok {
			continue
		}
		kept := make([]any, 0, len(parts))
		for _, rawP := range parts {
			if p, ok := rawP.(obj); ok && classifyGeminiPart(p) == partKindThought {
				if _, hasSig := geminiPartSig(p); !hasSig {
					continue
				}
			}
			kept = append(kept, rawP)
		}
		if len(kept) > 0 && len(kept) < len(parts) {
			c["parts"] = kept
			shrunk = true
		}
	}
	return shrunk
}

// marshalGeminiWithScrubFallback marshals body after applying patches:
//  1. Uses HTML-unescaped compact JSON encoding to avoid spurious expansion.
//  2. If restoring pushes the body over maxRequestBytes, retries with pure scrubbing only.
//  3. If pure scrubbing itself still slightly exceeds maxRequestBytes (e.g. sentinel
//     injection on a payload near 4 MiB), attempts to strip unsigned thought text and
//     NEVER fails open back to the poisoned raw body (P1-F01).
func marshalGeminiWithScrubFallback(rawOrig []byte, body obj, contents []any, patches []geminiTurnPatch) (out []byte, restored bool, fallback bool) {
	didRestore, didFallback := applyGeminiPatches(body, contents, patches, true)
	if !didRestore && !didFallback {
		return nil, false, false
	}
	encoded, err := marshalJSONCompact(body)
	if err == nil && len(encoded) <= maxRequestBytes {
		return encoded, didRestore, didFallback
	}
	if !didRestore {
		// Pure scrub itself slightly exceeded maxRequestBytes (e.g. sentinel expansion on ~4 MiB request):
		// try stripping unsigned thought text to fit, and still return scrubbed output rather than failing open!
		if stripThoughtTextForSize(body) {
			if shrunk, err2 := marshalJSONCompact(body); err2 == nil {
				return shrunk, false, true
			}
		}
		if err == nil && len(encoded) > 0 {
			return encoded, false, true
		}
		return nil, false, false
	}
	// Retry pure-scrub-only on a clean decode of rawOrig so we never drop scrubbing on oversize restore.
	var retryBody obj
	if len(rawOrig) == 0 || !decode(rawOrig, &retryBody) || retryBody == nil {
		return nil, false, false
	}
	retryContents, _ := retryBody["contents"].([]any)
	if len(retryContents) != len(contents) {
		return nil, false, false
	}
	_, fbOnly := applyGeminiPatches(retryBody, retryContents, patches, false)
	if !fbOnly {
		return nil, false, false
	}
	encoded, err = marshalJSONCompact(retryBody)
	if err != nil {
		return nil, false, false
	}
	if len(encoded) > maxRequestBytes && stripThoughtTextForSize(retryBody) {
		if shrunk, err2 := marshalJSONCompact(retryBody); err2 == nil {
			return shrunk, false, true
		}
	}
	return encoded, false, true
}

func replayGeminiDirect(requestID string, rawOrig []byte, body obj, a *attempt, callerKey, exactScope, turnScope digest, startPolicyGen uint64) []byte {
	plan := prepareGeminiReplay(body, callerKey, exactScope, turnScope)
	if !plan.valid {
		return nil
	}
	now := time.Now()
	mu.Lock()
	if policyGen != startPolicyGen || a.ruleGen <= authInvalidGen[a.authID] {
		// P1-R07: Policy changed mid-flight; do not commit old replay, but if the current
		// rule still protects this request, apply pure scrubbing under the latest policy.
		if matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel) {
			scrubPatches := buildGeminiPureScrubPatchesLocked(plan.contents, a.authID, a.model, a.requestedModel, currentCfg.CrossProtocolFallback, now)
			mu.Unlock()
			if len(scrubPatches) > 0 {
				if out, _, didFallback := marshalGeminiWithScrubFallback(rawOrig, body, plan.contents, scrubPatches); didFallback && out != nil {
					recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractGeminiBodySignatureDigests(body), now)
					trace(requestID, "cross_protocol_fallback")
					return out
				}
			}
			recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractGeminiBodySignatureDigests(body), now)
			return nil
		}
		mu.Unlock()
		return nil
	}
	if !matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel) {
		mu.Unlock()
		return nil
	}
	fbMode := currentCfg.CrossProtocolFallback
	patches, miss, _, _ := lookupGeminiMatchesLocked(requestID, a.authID, a.model, a.requestedModel, fbMode, plan, now, true)
	if miss {
		if len(saved) == 0 {
			traceLocked(requestID, "cache_miss_empty")
		} else {
			traceLocked(requestID, "cache_miss")
		}
	}
	a.prefix = plan.prefix
	a.historyHash = plan.historyHash
	a.crossSeq = plan.crossSeq
	if maxExp := now.Add(limit.Timeout); a.expires.After(maxExp) {
		a.expires = maxExp
	}
	if len(active) < maxActiveAttempts {
		setActiveLocked(requestID, a)
	}
	mu.Unlock()

	if len(patches) == 0 {
		recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractGeminiBodySignatureDigests(body), now)
		return nil
	}
	out, didRestore, didFallback := marshalGeminiWithScrubFallback(rawOrig, body, plan.contents, patches)
	recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractGeminiBodySignatureDigests(body), now)
	if out == nil {
		return nil
	}
	if didRestore {
		trace(requestID, "restored")
	}
	if didFallback {
		trace(requestID, "cross_protocol_fallback")
	}
	return out
}

// --- Gemini response parsing & capture ---

// extractGeminiTurnFromParts separates leading pure thoughts, visible parts, and
// signatures. lossy is true whenever the response contains ANY signature layout that
// geminiSavedTurn cannot map back to a unique, deterministic part position (P1-R05):
//   - signed non-trailing text part (followed by another text part)
//   - multiple signed text parts
//   - signed structured part
//   - pendingSig colliding with a first functionCall that already has its own signature
//   - multiple disjoint function-call groups or whitespace-separated function calls
//   - signed non-leading thought part
func extractGeminiTurnFromParts(parts []any) (savedTurn geminiSavedTurn, visible []any, observedSigs []string, hasPartialArgs bool, lossy bool) {
	seenVisible := false
	firstFunctionCallSeen := false
	callGroups := 0
	signedTextCount := 0
	sawSignedText := false
	sawWhitespaceAfterFC := false
	pendingSig := ""

	for _, raw := range parts {
		p, ok := raw.(obj)
		if !ok {
			continue
		}
		kind := classifyGeminiPart(p)
		sig, hasSig := geminiPartSig(p)
		admissibleSig := hasSig && isAdmissibleGeminiReplaySig(sig)
		if admissibleSig {
			observedSigs = append(observedSigs, sig)
		}

		if kind == partKindSigOnly {
			if hasSig {
				if !admissibleSig {
					lossy = true
					continue
				}
				if seenVisible {
					if callGroups == 0 {
						if savedTurn.TrailingTextSig != "" {
							lossy = true
						}
						savedTurn.TrailingTextSig = sig
						signedTextCount++
						sawSignedText = true
					} else {
						lossy = true
					}
				} else {
					if pendingSig != "" {
						lossy = true
					}
					pendingSig = sig
				}
			}
			continue
		}

		if kind == partKindThought {
			if !seenVisible {
				if hasSig && !admissibleSig {
					// P1-F03: Never cache leading thoughts carrying sentinels, carriers, or foreign prefixes.
					lossy = true
					continue
				}
				tc := maps.Clone(p)
				if admissibleSig {
					setGeminiPartSig(tc, sig)
				}
				savedTurn.LeadingThoughts = append(savedTurn.LeadingThoughts, tc)
			} else if hasSig && (!admissibleSig || sig != savedTurn.FirstFuncSig) {
				lossy = true
			}
			continue
		}

		seenVisible = true
		if kind == partKindFunctionCall {
			if sawWhitespaceAfterFC {
				// stableGeminiParts drops whitespace-only text, changing call-group boundaries.
				lossy = true
			}
			fc, _, _ := geminiPartFunctionCall(p)
			if _, hasPA := fc["partialArgs"]; hasPA {
				hasPartialArgs = true
			}
			if _, hasPA := fc["partial_args"]; hasPA {
				hasPartialArgs = true
			}
			if wc, _ := fc["willContinue"].(bool); wc {
				hasPartialArgs = true
			}
			if wc, _ := fc["will_continue"].(bool); wc {
				hasPartialArgs = true
			}
			savedTurn.HasFunctionCall = true
			if !firstFunctionCallSeen {
				firstFunctionCallSeen = true
				callGroups++
				if callGroups > 1 {
					lossy = true
				}
				if hasSig && !admissibleSig {
					lossy = true
				} else if admissibleSig {
					if pendingSig != "" && pendingSig != sig {
						lossy = true
					}
					if savedTurn.FirstFuncSig == "" {
						savedTurn.FirstFuncSig = sig
					}
				} else if pendingSig != "" && savedTurn.FirstFuncSig == "" {
					savedTurn.FirstFuncSig = pendingSig
				}
				pendingSig = ""
			} else if hasSig && (!admissibleSig || sig != savedTurn.FirstFuncSig) {
				lossy = true
			}
			visible = append(visible, p)
			continue
		}

		if kind == partKindStructured {
			if hasSig {
				lossy = true
			}
			firstFunctionCallSeen = false
			if pendingSig != "" {
				savedTurn.LeadingThoughts = append(savedTurn.LeadingThoughts, obj{
					"thought":          true,
					"text":             "",
					"thoughtSignature": pendingSig,
				})
				pendingSig = ""
			}
			visible = append(visible, p)
			continue
		}

		// Non-thought text part resets call group state (matching CPA gemini_sanitize.go).
		if firstFunctionCallSeen {
			if txt, _ := p["text"].(string); strings.TrimSpace(txt) == "" {
				sawWhitespaceAfterFC = true
			}
		}
		firstFunctionCallSeen = false
		if pendingSig != "" {
			savedTurn.LeadingThoughts = append(savedTurn.LeadingThoughts, obj{
				"thought":          true,
				"text":             "",
				"thoughtSignature": pendingSig,
			})
			pendingSig = ""
		}
		if kind == partKindText {
			if sawSignedText {
				// A previous text part was signed, and another text part follows it:
				// restoring onto lastTextIdx would shift the signature position!
				lossy = true
			}
			if hasSig && !admissibleSig {
				lossy = true
			} else if admissibleSig {
				signedTextCount++
				if signedTextCount > 1 {
					lossy = true
				}
				sawSignedText = true
				savedTurn.TrailingTextSig = sig
			}
		}
		visible = append(visible, p)
	}
	if pendingSig != "" && len(visible) > 0 && savedTurn.TrailingTextSig == "" && callGroups == 0 {
		savedTurn.TrailingTextSig = pendingSig
	}
	return savedTurn, visible, observedSigs, hasPartialArgs, lossy
}

func isAcceptableGeminiFinishReason(reason string, stream bool) bool {
	r := strings.ToUpper(strings.TrimSpace(reason))
	if stream {
		return r == "STOP" || r == "MAX_TOKENS"
	}
	return r == "" || r == "STOP" || r == "MAX_TOKENS"
}

type geminiStreamPart struct {
	part    obj
	kind    geminiPartKind
	textBuf strings.Builder
	isBuf   bool
}

type geminiStreamParser struct {
	pending        []byte
	parts          []*geminiStreamPart
	finishReason   string
	sawFinish      bool
	sawError       bool
	errPayload     string
	hasPartialArgs bool
	parsedBytes    int
	bufBytes       int
}

func (p *geminiStreamParser) retainedBytes() int {
	return cap(p.pending) + p.parsedBytes + p.bufBytes
}

func (p *geminiStreamParser) materializeParts() []any {
	out := make([]any, 0, len(p.parts))
	for _, sp := range p.parts {
		if sp.isBuf {
			cp := maps.Clone(sp.part)
			cp["text"] = sp.textBuf.String()
			out = append(out, cp)
		} else {
			out = append(out, sp.part)
		}
	}
	return out
}

func (p *geminiStreamParser) appendPending(data []byte, available, maxResp int) bool {
	if len(data) == 0 {
		return true
	}
	need := len(p.pending) + len(data)
	if need > cap(p.pending) {
		other := p.retainedBytes() - cap(p.pending)
		room := available - other
		if need > room {
			return false
		}
		capacity := min(room, maxResp, max(need, 2*cap(p.pending)))
		buf := make([]byte, len(p.pending), capacity)
		copy(buf, p.pending)
		p.pending = buf
	}
	p.pending = append(p.pending, data...)
	return true
}

func (p *geminiStreamParser) feed(chunk []byte, available, maxResp int) (done, aborted, budgetExceeded bool) {
	// Support single-frame raw JSON or single-frame "data: {...}" without trailing newline
	// (CPA's TranslateStream passes single JSON frames without a trailing newline).
	trimmedWhole := bytes.TrimSpace(chunk)
	if len(p.pending) == 0 && len(trimmedWhole) > 0 && bytes.IndexByte(trimmedWhole, '\n') < 0 {
		if bytes.Equal(trimmedWhole, []byte("[DONE]")) || bytes.Equal(trimmedWhole, []byte("data: [DONE]")) {
			if !p.sawFinish {
				return false, true, false
			}
			return true, false, false
		}
		candidate := trimmedWhole
		if bytes.HasPrefix(candidate, []byte("data:")) {
			candidate = bytes.TrimSpace(candidate[5:])
		}
		if len(candidate) > 0 && candidate[0] == '{' && json.Valid(candidate) {
			return p.processFrame(candidate, available)
		}
	}

	rest := chunk
	for len(rest) > 0 {
		nl := bytes.IndexByte(rest, '\n')
		if nl < 0 {
			if !p.appendPending(rest, available, maxResp) {
				return false, false, true
			}
			return false, false, false
		}
		var line []byte
		if len(p.pending) > 0 {
			if !p.appendPending(rest[:nl], available, maxResp) {
				return false, false, true
			}
			line = p.pending
		} else {
			line = rest[:nl]
		}
		rest = rest[nl+1:]

		lineDone, lineAborted, lineBudget := p.processLine(line, available)
		if len(p.pending) > 0 {
			if cap(p.pending) > 16<<10 {
				p.pending = nil
			} else {
				p.pending = p.pending[:0]
			}
		}
		if lineBudget {
			return false, false, true
		}
		if lineAborted {
			return false, true, false
		}
		if lineDone {
			return true, false, false
		}
	}
	return false, false, false
}

func (p *geminiStreamParser) processLine(line []byte, available int) (done, aborted, budgetExceeded bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] == ':' {
		return false, false, false
	}
	if bytes.HasPrefix(line, []byte("event:")) || bytes.HasPrefix(line, []byte("id:")) || bytes.HasPrefix(line, []byte("retry:")) {
		return false, false, false
	}
	if bytes.HasPrefix(line, []byte("data:")) {
		line = bytes.TrimSpace(line[5:])
	}
	if len(line) == 0 {
		return false, false, false
	}
	if bytes.Equal(line, []byte("[DONE]")) {
		if !p.sawFinish {
			return false, true, false
		}
		return true, false, false
	}
	return p.processFrame(line, available)
}

func (p *geminiStreamParser) processFrame(frame []byte, available int) (done, aborted, budgetExceeded bool) {
	// P1-R06: Check raw frame size against remaining budget BEFORE JSON decoding.
	if len(frame) > available-p.retainedBytes() {
		return false, false, true
	}
	var env struct {
		Candidates []struct {
			Index        int    `json:"index"`
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []any `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		Error json.RawMessage `json:"error"`
	}
	if !decode(frame, &env) {
		return false, true, false
	}
	if len(env.Candidates) == 0 {
		if trimmedErr := bytes.TrimSpace(env.Error); len(trimmedErr) > 0 && !bytes.Equal(trimmedErr, []byte("null")) {
			p.sawError = true
			if len(trimmedErr) <= 4096 {
				p.errPayload = string(trimmedErr)
			} else {
				p.errPayload = string(trimmedErr[:4096])
			}
			return false, true, false
		}
		return false, false, false
	}
	// Only aggregate candidate index 0 so multi-candidate streams never interleave.
	candIdx := -1
	for i := range env.Candidates {
		if env.Candidates[i].Index == 0 {
			candIdx = i
			break
		}
	}
	if candIdx < 0 {
		return false, false, false
	}
	cand := env.Candidates[candIdx]
	if cand.FinishReason != "" {
		p.finishReason = cand.FinishReason
		p.sawFinish = true
	}
	// Charge full conservative frame size once for any structured/functionCall parts in the frame
	// instead of dividing by total part count (P1-R06).
	frameCharged := false
	chargeStructured := func() bool {
		cost := geminiPartOverhead
		if !frameCharged {
			cost += len(frame)
			frameCharged = true
		}
		p.parsedBytes += cost
		return p.retainedBytes() <= available
	}
	for _, rawPart := range cand.Content.Parts {
		part, ok := rawPart.(obj)
		if !ok {
			continue
		}
		kind := classifyGeminiPart(part)
		if kind == partKindFunctionCall {
			if len(p.parts) >= maxGeminiStreamParts {
				return false, false, true
			}
			fc, _, _ := geminiPartFunctionCall(part)
			if _, hasPA := fc["partialArgs"]; hasPA {
				p.hasPartialArgs = true
			}
			if _, hasPA := fc["partial_args"]; hasPA {
				p.hasPartialArgs = true
			}
			if wc, _ := fc["willContinue"].(bool); wc {
				p.hasPartialArgs = true
			}
			if wc, _ := fc["will_continue"].(bool); wc {
				p.hasPartialArgs = true
			}
			if !chargeStructured() {
				return false, false, true
			}
			p.parts = append(p.parts, &geminiStreamPart{part: part, kind: kind})
			continue
		}
		if kind == partKindText || kind == partKindThought {
			txt, _ := part["text"].(string)
			sig, hasSig := geminiPartSig(part)
			if n := len(p.parts); n > 0 {
				prev := p.parts[n-1]
				if prev.isBuf && prev.kind == kind {
					if _, prevHasSig := geminiPartSig(prev.part); !prevHasSig {
						if len(txt)+p.retainedBytes() > available {
							return false, false, true
						}
						prevCap := prev.textBuf.Cap()
						prev.textBuf.WriteString(txt)
						p.bufBytes += prev.textBuf.Cap() - prevCap
						if hasSig {
							setGeminiPartSig(prev.part, sig)
							p.parsedBytes += len(sig)
						}
						if p.retainedBytes() > available {
							return false, false, true
						}
						continue
					}
				}
			}
			if len(p.parts) >= maxGeminiStreamParts {
				return false, false, true
			}
			sp := &geminiStreamPart{part: maps.Clone(part), kind: kind, isBuf: true}
			delete(sp.part, "text")
			sp.textBuf.WriteString(txt)
			p.bufBytes += sp.textBuf.Cap()
			p.parsedBytes += geminiPartOverhead + len(sig)
			if p.retainedBytes() > available {
				return false, false, true
			}
			p.parts = append(p.parts, sp)
			continue
		}
		if len(p.parts) >= maxGeminiStreamParts {
			return false, false, true
		}
		if !chargeStructured() {
			return false, false, true
		}
		p.parts = append(p.parts, &geminiStreamPart{part: part, kind: kind})
	}
	return false, false, false
}

func finalizeGeminiCapture(id, authID, model, requestedModel string, callerKey, scope, prefix, historyHash, prevCrossSeq digest, streamParts []any, finishReason string, hasPartialArgs bool, rawNonStream []byte, stream bool, startCacheGen, startRuleGen uint64, ttl time.Duration) {
	parts := streamParts
	if !stream {
		var resp struct {
			Candidates []struct {
				Index        int    `json:"index"`
				FinishReason string `json:"finishReason"`
				Content      struct {
					Parts []any `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if !decode(rawNonStream, &resp) || len(resp.Candidates) == 0 {
			trace(id, "no_signed_tool")
			return
		}
		// P1-R04: Strictly require candidate index 0 (matching stream parser).
		candIdx := -1
		for i := range resp.Candidates {
			if resp.Candidates[i].Index == 0 {
				candIdx = i
				break
			}
		}
		if candIdx < 0 {
			trace(id, "no_signed_tool")
			return
		}
		finishReason = resp.Candidates[candIdx].FinishReason
		parts = resp.Candidates[candIdx].Content.Parts
	}
	if !isAcceptableGeminiFinishReason(finishReason, stream) {
		trace(id, "no_signed_tool")
		return
	}
	savedTurn, visible, observedSigs, extractedPartial, lossy := extractGeminiTurnFromParts(parts)
	if extractedPartial {
		hasPartialArgs = true
	}
	if len(observedSigs) == 0 && !savedTurn.hasSignature() {
		trace(id, "no_signed_tool")
		return
	}

	// Only cache into replay store when lossless and complete:
	// - Tool turns require FirstFuncSig (P1-09) and non-MAX_TOKENS finish (P1-08)
	// - Plain-text turns only use exact-prefix caching (byTurn disabled via zero turnKey, P0-R01)
	// - Tool turns chain byTurn over the FULL canonical conversation historyHash (P0-R01)
	var raw []byte
	var key, turnKey, crossSeqKey, crossTurnKey digest
	meta := entryMeta{scope: scope}
	isTruncated := strings.EqualFold(strings.TrimSpace(finishReason), "MAX_TOKENS")
	canCacheTurn := !hasPartialArgs && !lossy && savedTurn.hasSignature() && len(visible) > 0
	if savedTurn.HasFunctionCall && (savedTurn.FirstFuncSig == "" || isTruncated) {
		canCacheTurn = false
	}
	if canCacheTurn {
		stableVis := stableGeminiParts(visible)
		if len(stableVis) == 0 {
			canCacheTurn = false
		} else {
			visibleTurn := obj{"role": "model", "parts": stableVis}
			key = hash([]any{prefix, visibleTurn})
			if savedTurn.HasFunctionCall && historyHash != (digest{}) {
				turnKey = hash([]any{historyHash, visibleTurn})
			}
			if savedTurn.HasFunctionCall {
				if ct := canonicalCrossToolItemsFromGemini(visible); ct.ok {
					crossSeqKey, crossTurnKey = computeCrossTurnKeys(callerKey, prevCrossSeq, ct.items)
					meta.capTools = ct.toolCount
					meta.capHasText = ct.hasText
					meta.capTextHash = ct.textHash
					meta.capToolNamesHash = ct.toolNamesHash
					meta.capToolArgsHash = ct.toolArgsHash
				}
			}
			var err error
			raw, err = json.Marshal(savedTurn)
			if err != nil {
				trace(id, "cache_full")
				return
			}
		}
	}
	savedDigests := sigDigests(savedTurn.signatures())

	mu.Lock()
	defer mu.Unlock()
	if cacheGen != startCacheGen || startRuleGen <= authInvalidGen[authID] || !matchesRequestWithAliasesLocked(rules, authID, model, requestedModel) {
		return
	}
	now := time.Now()
	if limit.TTL > 0 && limit.TTL < ttl {
		ttl = limit.TTL
	}
	sweepExpiredLocked(id, now)
	exp := now.Add(ttl)
	provExp := now.Add(limit.effectiveProvenanceTTL())

	// Always record signature provenance (even for partialArgs, lossy, or truncated turns)
	// so cross-protocol auto/strict fallback recognizes native signatures accurately.
	recordSigOwnerWithAliasLocked(observedSigs, authID, targetFormatGemini, model, requestedModel, provExp, now)

	if !canCacheTurn {
		traceLocked(id, "provenance_recorded")
		return
	}
	storeSavedEntryLocked(id, authID, model, requestedModel, targetFormatGemini, callerKey, key, turnKey, crossSeqKey, crossTurnKey, meta, raw, savedDigests, exp, now)
}
