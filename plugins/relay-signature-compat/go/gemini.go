package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"strings"
	"time"
)

const (
	targetFormatClaude = "claude"
	targetFormatGemini = "gemini"

	geminiBypassSentinel = "skip_thought_signature_validator"
	geminiContextBypass  = "context_engineering_is_the_way_to_go"
	cpaGeminiCarrierPfx  = "cpa-gemini-carrier-v1:"
	cpaCommentaryMarker  = "cpa:commentary:v1"

	maxSigOwnerEntries   = 4096
	maxOwnersPerSig      = 8
	maxGeminiStreamParts = 256
	geminiPartOverhead   = 256
)

func isSupportedTargetFormat(format string) bool {
	return format == targetFormatClaude || format == targetFormatGemini
}

// --- Bounded multi-owner signature provenance ---

type sigOwnerScope struct {
	authID       string
	targetFormat string
	model        string
	expires      time.Time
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
	return out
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
	if len(s) < 12 {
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
	if authID == "" || !isSupportedTargetFormat(targetFormat) || len(sigs) == 0 {
		return
	}
	if sigOwner == nil {
		sigOwner = map[digest]sigOwnerRecord{}
	}
	for _, raw := range sigs {
		sig := normalizeSigPayload(raw)
		if sig == "" || isGeminiBypassSentinel(sig) {
			continue
		}
		k := sigDigest(sig)
		rec, exists := sigOwner[k]
		if exists {
			rec.owners = pruneExpiredOwners(rec.owners, now)
		} else if len(sigOwner) >= maxSigOwnerEntries {
			evictOldestSigOwnerLocked(now)
		}
		updated := false
		for i := range rec.owners {
			if rec.owners[i].authID == authID && rec.owners[i].targetFormat == targetFormat && rec.owners[i].model == model {
				if exp.After(rec.owners[i].expires) {
					rec.owners[i].expires = exp
				}
				updated = true
				break
			}
		}
		if !updated {
			if len(rec.owners) >= maxOwnersPerSig {
				victim := 0
				for i := 1; i < len(rec.owners); i++ {
					if rec.owners[i].expires.Before(rec.owners[victim].expires) {
						victim = i
					}
				}
				rec.owners[victim] = sigOwnerScope{authID: authID, targetFormat: targetFormat, model: model, expires: exp}
			} else {
				rec.owners = append(rec.owners, sigOwnerScope{authID: authID, targetFormat: targetFormat, model: model, expires: exp})
			}
		}
		lruSeq++
		rec.seq = lruSeq
		sigOwner[k] = rec
	}
}

func evictOldestSigOwnerLocked(now time.Time) {
	swept := false
	for k, rec := range sigOwner {
		rec.owners = pruneExpiredOwners(rec.owners, now)
		if len(rec.owners) == 0 {
			delete(sigOwner, k)
			swept = true
		} else {
			sigOwner[k] = rec
		}
	}
	if swept && len(sigOwner) < maxSigOwnerEntries {
		return
	}
	var victim digest
	var minSeq uint64
	first := true
	for k, rec := range sigOwner {
		if first || rec.seq < minSeq {
			first = false
			minSeq = rec.seq
			victim = k
		}
	}
	if !first {
		delete(sigOwner, victim)
	}
}

// renewSigOwnerDigestsLocked extends TTL only for already-existing matching owner scopes.
// It never decodes cached JSON and never creates or overwrites other owners.
func renewSigOwnerDigestsLocked(digests []digest, authID, targetFormat string, newExp, now time.Time) {
	if len(digests) == 0 || authID == "" || !isSupportedTargetFormat(targetFormat) {
		return
	}
	for _, k := range digests {
		rec, ok := sigOwner[k]
		if !ok {
			continue
		}
		rec.owners = pruneExpiredOwners(rec.owners, now)
		if len(rec.owners) == 0 {
			delete(sigOwner, k)
			continue
		}
		changed := false
		for i := range rec.owners {
			if rec.owners[i].authID == authID && rec.owners[i].targetFormat == targetFormat {
				if newExp.After(rec.owners[i].expires) {
					rec.owners[i].expires = newExp
					changed = true
				}
			}
		}
		if changed {
			lruSeq++
			rec.seq = lruSeq
		}
		sigOwner[k] = rec
	}
}

func classifySigLocked(rawSig, authID, targetFormat string, now time.Time) sigClassification {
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
	if rec, ok := sigOwner[k]; ok {
		rec.owners = pruneExpiredOwners(rec.owners, now)
		if len(rec.owners) == 0 {
			delete(sigOwner, k)
		} else {
			matchedLocal := false
			for i := range rec.owners {
				if rec.owners[i].targetFormat == targetFormat && rec.owners[i].authID == authID {
					matchedLocal = true
					if limit.TTL > 0 {
						if newExp := now.Add(limit.TTL); newExp.After(rec.owners[i].expires) {
							rec.owners[i].expires = newExp
						}
					}
				}
			}
			if matchedLocal {
				lruSeq++
				rec.seq = lruSeq
				sigOwner[k] = rec
				return sigClassLocal
			}
			sigOwner[k] = rec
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

// scrubForeignClaudeLocked removes thinking blocks whose signature belongs to
// another protocol/credential or carries a Gemini sentinel/carrier marker.
// If stripping foreign blocks leaves an assistant turn completely empty, that
// poisoned turn is removed from messages (when other messages remain).
func scrubForeignClaudeLocked(body obj, authID, fallbackMode string, now time.Time) bool {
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
				cls := classifySigLocked(sig, authID, targetFormatClaude, now)
				if cls == sigClassKnownForeign || cls == sigClassExplicitForeign || cls == sigClassSentinel {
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
			// Drop foreign-thinking-only dead turn so poisoned signatures never reach upstream.
			continue
		}
		m["content"] = filtered
		nextMsgs = append(nextMsgs, m)
	}
	if changed && len(nextMsgs) > 0 {
		body["messages"] = nextMsgs
		return true
	}
	return false
}

// scrubForeignClaudeForGeminiLocked is a tool-less safety net when a Claude
// client switches to a Gemini/Vertex channel without declaring any function tools.
func scrubForeignClaudeForGeminiLocked(body obj, authID, fallbackMode string, now time.Time) bool {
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
				cls := classifySigLocked(sig, authID, targetFormatGemini, now)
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
	if changed && len(nextMsgs) > 0 {
		body["messages"] = nextMsgs
		return true
	}
	return false
}

// scrubForeignGeminiForClaudeLocked is the symmetric tool-less safety net when a
// Gemini client switches to a Claude channel without declaring any function tools.
func scrubForeignGeminiForClaudeLocked(body obj, authID, fallbackMode string, now time.Time) bool {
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
			cls := classifySigLocked(sig, authID, targetFormatClaude, now)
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
	if changed && len(nextContents) > 0 {
		body["contents"] = nextContents
		return true
	}
	return false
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
// and volatile call IDs so exact-prefix and anchored turn keys stay invariant across
// translator round-trips, while NEVER dropping functionCall or structured parts.
func stableGeminiParts(parts []any) []any {
	merged := make([]any, 0, len(parts))
	for _, raw := range parts {
		p, ok := raw.(obj)
		if !ok {
			merged = append(merged, raw)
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
				if n := len(merged); n > 0 {
					if prev, ok := merged[n-1].(obj); ok && len(prev) == 1 {
						if prevTxt, ok := prev["text"].(string); ok {
							pc := maps.Clone(prev)
							pc["text"] = prevTxt + txt
							merged[n-1] = pc
							continue
						}
					}
				}
			}
		}
		merged = append(merged, c)
	}
	out := make([]any, 0, len(merged))
	for _, raw := range merged {
		if p, ok := raw.(obj); ok && len(p) == 1 {
			if txt, ok := p["text"].(string); ok && strings.TrimSpace(txt) == "" {
				continue
			}
		}
		out = append(out, raw)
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
	if g.FirstFuncSig != "" || g.TrailingTextSig != "" {
		return true
	}
	for _, t := range g.LeadingThoughts {
		if sig, ok := geminiPartSig(t); ok && sig != "" {
			return true
		}
	}
	return false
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
// including strict one-to-one ID-to-name consumption when IDs are present.
func geminiTurnComplete(modelParts, nextUserParts []any) bool {
	expectedByName := map[string]int{}
	callByID := map[string]string{}
	callCount := 0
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
		}
	}
	if callCount == 0 {
		return true
	}
	matchedCount := 0
	remainingIDs := maps.Clone(callByID)
	sawResponseID := false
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
			sawResponseID = true
			if len(callByID) > 0 {
				wantName, exists := remainingIDs[id]
				if !exists || wantName != name {
					return false
				}
				delete(remainingIDs, id)
			}
		}
	}
	if matchedCount != callCount {
		return false
	}
	if len(callByID) > 0 && sawResponseID && len(remainingIDs) != 0 {
		return false
	}
	return true
}

type geminiReplayCandidate struct {
	msgIdx          int
	prefix          digest
	turnKey         digest
	hasFunctionCall bool
	canByTurn       bool
	canReplay       bool
}

type geminiReplayPlan struct {
	callerKey       digest
	scope           digest
	prefix          digest
	firstUserAnchor digest
	prevUserAnchor  digest
	candidates      []geminiReplayCandidate
	contents        []any
	valid           bool
}

func prepareGeminiReplay(body obj, callerKey, scope digest) geminiReplayPlan {
	contents, ok := body["contents"].([]any)
	if !ok {
		return geminiReplayPlan{}
	}
	prefix := hash([]any{scope, stableGeminiSystem(body), stableGeminiTools(body)})
	var cands []geminiReplayCandidate
	var firstUserAnchor, prevUserAnchor digest
	hasFirstUser := false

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
		turnDigest := hash(keyTurn)
		prefix = hash([]any{prefix, keyTurn})

		if !isModel {
			if !hasFirstUser {
				firstUserAnchor = turnDigest
				hasFirstUser = true
			}
			prevUserAnchor = turnDigest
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
		canReplay := i+1 < len(contents) && len(stableParts) > 0
		// P0-01: Disallow byTurn for plain-text turns; anchor tool byTurn to conversation user history.
		canByTurn := canReplay && hasFC && hasFirstUser
		var turnKey digest
		if canByTurn {
			turnKey = hash([]any{scope, firstUserAnchor, prevUserAnchor, keyTurn})
		}
		cands = append(cands, geminiReplayCandidate{
			msgIdx:          i,
			prefix:          prefix,
			turnKey:         turnKey,
			hasFunctionCall: hasFC,
			canByTurn:       canByTurn,
			canReplay:       canReplay,
		})
	}
	return geminiReplayPlan{
		callerKey:       callerKey,
		scope:           scope,
		prefix:          prefix,
		firstUserAnchor: firstUserAnchor,
		prevUserAnchor:  prevUserAnchor,
		candidates:      cands,
		contents:        contents,
		valid:           true,
	}
}

type geminiTurnPatch struct {
	msgIdx       int
	restored     []byte
	fallback     []any
	dropTurn     bool
	usedFallback bool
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
func buildGeminiFallbackPartsLocked(parts []any, authID, fallbackMode string, now time.Time) ([]any, bool, bool) {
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
			cls := classifySigLocked(sig, authID, targetFormatGemini, now)
			switch cls {
			case sigClassLocal:
				// Verified native signature for this credential & protocol.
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
		if kind == partKindThought && scrubSig {
			txt, _ := pc["text"].(string)
			if strings.TrimSpace(txt) == "" {
				changed = true
				continue
			}
			if deleteGeminiPartSig(pc) {
				changed = true
			}
			out = append(out, pc)
			continue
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
		// All parts were foreign empty thought/signature-only carriers: signal dropping the turn.
		return nil, true, true
	}
	return out, true, false
}

func lookupGeminiMatchesLocked(requestID, authID, fallbackMode string, plan geminiReplayPlan, now time.Time, recordMetrics bool) (patches []geminiTurnPatch, miss bool, restoredAny bool, fallbackAny bool) {
	fallbackBlocked := isFallbackBlockedLocked(plan.callerKey, now)
	var turnFreq map[digest]int
	if !fallbackBlocked && len(plan.candidates) > 1 {
		turnFreq = make(map[digest]int, len(plan.candidates))
		for _, c := range plan.candidates {
			if c.canByTurn {
				turnFreq[c.turnKey]++
			}
		}
	}
	restoredBytes := 0
	tracedHit := false
	tracedTurnHit := false

	for _, cand := range plan.candidates {
		cObj, _ := plan.contents[cand.msgIdx].(obj)
		parts, _ := cObj["parts"].([]any)

		// Stage 1: Try exact-prefix or anchored-byTurn cache replay for eligible historical turns.
		restoredThisTurn := false
		if cand.canReplay {
			nextObj, _ := plan.contents[cand.msgIdx+1].(obj)
			nextParts, _ := nextObj["parts"].([]any)

			// Check if this turn already carries a proven-local tool signature (avoid weak byTurn overwrite).
			hasLocalFirstSig := false
			if cand.hasFunctionCall {
				if firstSig, okSig := firstGeminiFuncSig(parts); okSig && classifySigLocked(firstSig, authID, targetFormatGemini, now) == sigClassLocal {
					hasLocalFirstSig = true
				}
			}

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
			if !ok && cand.canByTurn && !hasLocalFirstSig && !fallbackBlocked && turnFreq[cand.turnKey] <= 1 {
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

			if ok && v.targetFormat == targetFormatGemini {
				if cand.hasFunctionCall {
					if isGeminiModelRole(nextObj["role"]) || !geminiTurnComplete(parts, nextParts) {
						if recordMetrics {
							traceLocked(requestID, "result_mismatch")
						}
						ok = false
					}
				}
			} else {
				ok = false
			}

			if ok {
				if restoredBytes+len(v.signed) > maxRequestBytes {
					if recordMetrics {
						traceLocked(requestID, "ineligible_body_size")
					}
					// Fall through to Stage 2 fallback scrubbing so foreign signatures never leak!
				} else {
					if recordMetrics {
						if hitEvent == "cache_hit_turn" {
							if !tracedTurnHit {
								traceLocked(requestID, hitEvent)
								tracedTurnHit = true
							} else {
								eventCounts[hitEvent]++
							}
						} else {
							if !tracedHit {
								traceLocked(requestID, hitEvent)
								tracedHit = true
							} else {
								eventCounts[hitEvent]++
							}
						}
					}
					restoredBytes += len(v.signed)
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
						// Renew sigOwner via precomputed digests (zero JSON decoding under mu).
						renewSigOwnerDigestsLocked(v.sigDigests, v.authID, targetFormatGemini, v.expires, now)
					}
					saved[hitKey] = v
					patches = append(patches, geminiTurnPatch{msgIdx: cand.msgIdx, restored: v.signed})
					restoredAny = true
					restoredThisTurn = true
				}
			} else if cand.hasFunctionCall && !hasLocalFirstSig {
				miss = true
			}
		}

		// Stage 2: Unified fallback scrubbing for EVERY un-restored model turn (including trailing
		// model turns, thought-only turns, and budget-rejected turns).
		if !restoredThisTurn {
			if fbParts, changed, dropTurn := buildGeminiFallbackPartsLocked(parts, authID, fallbackMode, now); changed {
				patches = append(patches, geminiTurnPatch{
					msgIdx:       cand.msgIdx,
					fallback:     fbParts,
					dropTurn:     dropTurn,
					usedFallback: true,
				})
				fallbackAny = true
			}
		}
	}
	return patches, miss, restoredAny, fallbackAny
}

func applyGeminiPatches(body obj, contents []any, patches []geminiTurnPatch) (restored bool, fallback bool) {
	dropIndices := map[int]bool{}
	for _, patch := range patches {
		c, ok := contents[patch.msgIdx].(obj)
		if !ok {
			continue
		}
		if patch.dropTurn {
			dropIndices[patch.msgIdx] = true
			fallback = true
			continue
		}
		if patch.restored != nil {
			var savedTurn geminiSavedTurn
			if !decode(patch.restored, &savedTurn) {
				continue
			}
			parts, _ := c["parts"].([]any)
			nextParts := make([]any, 0, len(savedTurn.LeadingThoughts)+len(parts))
			for _, t := range savedTurn.LeadingThoughts {
				nextParts = append(nextParts, maps.Clone(t))
			}
			firstFCApplied := false
			lastTextIdx := -1
			for _, raw := range parts {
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
					if !firstFCApplied && savedTurn.FirstFuncSig != "" {
						setGeminiPartSig(pc, savedTurn.FirstFuncSig)
						firstFCApplied = true
					} else if savedTurn.FirstFuncSig != "" {
						deleteGeminiPartSig(pc)
					}
				} else if kind == partKindText {
					if savedTurn.TrailingTextSig != "" {
						deleteGeminiPartSig(pc)
					}
					lastTextIdx = len(nextParts)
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
		} else if patch.fallback != nil {
			c["parts"] = patch.fallback
			fallback = true
		}
	}
	if len(dropIndices) > 0 && len(dropIndices) < len(contents) {
		filtered := make([]any, 0, len(contents)-len(dropIndices))
		for i, c := range contents {
			if !dropIndices[i] {
				filtered = append(filtered, c)
			}
		}
		body["contents"] = filtered
	}
	return restored, fallback
}

func replayGeminiDirect(requestID string, body obj, a *attempt, callerKey, scope digest, startPolicyGen uint64) []byte {
	plan := prepareGeminiReplay(body, callerKey, scope)
	if !plan.valid {
		return nil
	}
	now := time.Now()
	mu.Lock()
	if policyGen != startPolicyGen || a.ruleGen <= authInvalidGen[a.authID] || !rules.matches(a.authID, a.model) {
		mu.Unlock()
		return nil
	}
	fbMode := currentCfg.CrossProtocolFallback
	patches, miss, _, _ := lookupGeminiMatchesLocked(requestID, a.authID, fbMode, plan, now, true)
	if miss {
		if len(saved) == 0 {
			traceLocked(requestID, "cache_miss_empty")
		} else {
			traceLocked(requestID, "cache_miss")
		}
	}
	a.prefix = plan.prefix
	a.firstUserAnchor = plan.firstUserAnchor
	a.prevUserAnchor = plan.prevUserAnchor
	if maxExp := now.Add(limit.Timeout); a.expires.After(maxExp) {
		a.expires = maxExp
	}
	if len(active) < maxActiveAttempts {
		setActiveLocked(requestID, a)
	}
	mu.Unlock()

	if len(patches) == 0 {
		return nil
	}
	didRestore, didFallback := applyGeminiPatches(body, plan.contents, patches)
	if !didRestore && !didFallback {
		return nil
	}
	if didRestore {
		trace(requestID, "restored")
	}
	if didFallback {
		trace(requestID, "cross_protocol_fallback")
	}
	out, err := json.Marshal(body)
	if err != nil || len(out) > maxRequestBytes {
		return nil
	}
	return out
}

// --- Gemini response parsing & capture ---

// extractGeminiTurnFromParts separates leading pure thoughts, visible parts, and
// signatures. lossy is true whenever the response contains a signature layout that
// geminiSavedTurn cannot represent losslessly (e.g. multiple signed text parts,
// multiple disjoint function-call groups, or interleaved non-leading signed thoughts);
// in those cases provenance is still recorded, while replay caching is skipped safely.
func extractGeminiTurnFromParts(parts []any) (savedTurn geminiSavedTurn, visible []any, observedSigs []string, hasPartialArgs bool, lossy bool) {
	seenVisible := false
	firstFunctionCallSeen := false
	callGroups := 0
	signedTextCount := 0
	pendingSig := ""

	for _, raw := range parts {
		p, ok := raw.(obj)
		if !ok {
			continue
		}
		kind := classifyGeminiPart(p)
		sig, hasSig := geminiPartSig(p)
		if hasSig && !isGeminiBypassSentinel(sig) {
			observedSigs = append(observedSigs, sig)
		}

		if kind == partKindSigOnly {
			if hasSig && !isGeminiBypassSentinel(sig) {
				if seenVisible {
					if callGroups == 0 {
						if savedTurn.TrailingTextSig != "" {
							lossy = true
						}
						savedTurn.TrailingTextSig = sig
						signedTextCount++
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
				tc := maps.Clone(p)
				if hasSig {
					setGeminiPartSig(tc, sig)
				}
				savedTurn.LeadingThoughts = append(savedTurn.LeadingThoughts, tc)
			} else if hasSig {
				lossy = true
			}
			continue
		}

		seenVisible = true
		if kind == partKindFunctionCall {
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
				if hasSig && !isGeminiBypassSentinel(sig) {
					if savedTurn.FirstFuncSig == "" {
						savedTurn.FirstFuncSig = sig
					}
				} else if pendingSig != "" && savedTurn.FirstFuncSig == "" {
					savedTurn.FirstFuncSig = pendingSig
				}
				pendingSig = ""
			} else if hasSig && !isGeminiBypassSentinel(sig) {
				lossy = true
			}
			visible = append(visible, p)
			continue
		}

		// Non-thought visible part resets call group state (matching CPA gemini_sanitize.go).
		firstFunctionCallSeen = false
		if pendingSig != "" {
			savedTurn.LeadingThoughts = append(savedTurn.LeadingThoughts, obj{
				"thought":          true,
				"text":             "",
				"thoughtSignature": pendingSig,
			})
			pendingSig = ""
		}
		if kind == partKindText && hasSig && !isGeminiBypassSentinel(sig) {
			signedTextCount++
			if signedTextCount > 1 {
				lossy = true
			}
			savedTurn.TrailingTextSig = sig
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
	var env struct {
		Candidates []struct {
			Index        int    `json:"index"`
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []any `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if !decode(frame, &env) {
		return false, true, false
	}
	if len(env.Candidates) == 0 {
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
	perPartRaw := len(frame) / max(1, len(cand.Content.Parts))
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
			p.parsedBytes += perPartRaw + geminiPartOverhead
			if p.retainedBytes() > available {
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
		p.parsedBytes += perPartRaw + geminiPartOverhead
		if p.retainedBytes() > available {
			return false, false, true
		}
		p.parts = append(p.parts, &geminiStreamPart{part: part, kind: kind})
	}
	return false, false, false
}

func finalizeGeminiCapture(id, authID, model string, callerKey, scope, prefix, firstUserAnchor, prevUserAnchor digest, streamParts []any, finishReason string, hasPartialArgs bool, rawNonStream []byte, stream bool, startCacheGen, startRuleGen uint64, ttl time.Duration) {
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
		candIdx := 0
		for i := range resp.Candidates {
			if resp.Candidates[i].Index == 0 {
				candIdx = i
				break
			}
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
	// - Plain-text turns only use exact-prefix caching (byTurn disabled via zero turnKey, P0-01)
	var raw []byte
	var key, turnKey digest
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
			if savedTurn.HasFunctionCall && firstUserAnchor != (digest{}) {
				turnKey = hash([]any{scope, firstUserAnchor, prevUserAnchor, visibleTurn})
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
	if cacheGen != startCacheGen || startRuleGen <= authInvalidGen[authID] || !rules.matches(authID, model) {
		return
	}
	now := time.Now()
	if limit.TTL > 0 && limit.TTL < ttl {
		ttl = limit.TTL
	}
	sweepExpiredLocked(id, now)
	exp := now.Add(ttl)

	// Always record signature provenance (even for partialArgs, lossy, or truncated turns)
	// so cross-protocol auto/strict fallback recognizes native signatures accurately.
	recordSigOwnerLocked(observedSigs, authID, targetFormatGemini, model, exp, now)

	if !canCacheTurn {
		traceLocked(id, "provenance_recorded")
		return
	}
	storeSavedEntryLocked(id, authID, model, targetFormatGemini, callerKey, key, turnKey, raw, savedDigests, exp, now)
}
