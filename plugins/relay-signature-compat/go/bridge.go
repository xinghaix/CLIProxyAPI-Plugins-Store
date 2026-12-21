package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// CPA 8.1.27 omits request IDs on both native translation hooks.
// Bind a 192-bit random ticket to the selected attempt and index active attempts by token.
type translation struct {
	exactScope    digest
	scope         digest
	token, source string
	target        string
	normalized    bool
}

// Cleanup must survive attempt expiry or a config reset between translation passes.
// ticketPrefix is 32 printable ASCII bytes (no JSON escaping), so its 3 Base64 alignment
// phases let observe() locate the ticket without decoding megabyte-scale OriginalRequest.
var (
	ticketPrefix      = "[rsc:" + rand.Text() + ":"
	ticketPrefixBytes = []byte(ticketPrefix)
	ticketPattern     = regexp.MustCompile(regexp.QuoteMeta(ticketPrefix) + `[0-9a-f]{48}[dn]\]`)
	ticketB64Needles  = buildTicketB64Needles(ticketPrefixBytes)
)

func buildTicketB64Needles(prefix []byte) [3][]byte {
	return [3][]byte{
		[]byte(base64.StdEncoding.EncodeToString(prefix[0:30])),
		[]byte(base64.StdEncoding.EncodeToString(prefix[1:31])),
		[]byte(base64.StdEncoding.EncodeToString(prefix[2:32])),
	}
}

func allowedToolSet(body obj) (map[string]bool, bool) {
	tc, ok := body["tool_choice"].(obj)
	if !ok || tc["type"] != "allowed_tools" {
		return nil, false
	}
	var list []any
	if at, ok := tc["allowed_tools"].(obj); ok {
		list, _ = at["tools"].([]any)
	}
	if len(list) == 0 {
		list, _ = tc["tools"].([]any)
	}
	allowed := map[string]bool{}
	for _, raw := range list {
		m, _ := raw.(obj)
		if fn, ok := m["function"].(obj); ok {
			if n, _ := fn["name"].(string); strings.TrimSpace(n) != "" {
				allowed[strings.TrimSpace(n)] = true
				continue
			}
		}
		if n, _ := m["name"].(string); strings.TrimSpace(n) != "" {
			allowed[strings.TrimSpace(n)] = true
		}
	}
	return allowed, true
}

func candidateTools(body obj, source string) []obj {
	tools, _ := body["tools"].([]any)
	allowed, hasAllowed := allowedToolSet(body)
	var out []obj
	add := func(target obj, name string) {
		if target == nil || strings.TrimSpace(name) == "" {
			return
		}
		if hasAllowed && !allowed[strings.TrimSpace(name)] {
			return
		}
		out = append(out, target)
	}
	for _, item := range tools {
		t, ok := item.(obj)
		if !ok {
			continue
		}
		if def, _ := t["defer_loading"].(bool); def {
			continue
		}
		if source == targetFormatGemini {
			for _, key := range []string{"functionDeclarations", "function_declarations"} {
				if ds, ok := t[key].([]any); ok {
					for _, d := range ds {
						if f, ok := d.(obj); ok {
							name, _ := f["name"].(string)
							add(f, name)
						}
					}
				}
			}
			continue
		}
		typ, _ := t["type"].(string)
		// Custom tools can have instructions appended after the ticket by CPA.
		if typ != "" && typ != "function" {
			continue
		}
		if source == "openai" && typ != "function" {
			continue
		}
		if source == targetFormatClaude {
			// CPA gemini_claude_request only copies Claude tools that have an object input_schema.
			if _, hasSchema := t["input_schema"].(obj); !hasSchema {
				continue
			}
		}
		if f, ok := t["function"].(obj); ok {
			name, _ := t["name"].(string)
			if strings.TrimSpace(name) == "" {
				name, _ = f["name"].(string)
			}
			// Responses reads top-level description first when non-empty, else function.description.
			if desc, ok := t["description"].(string); source != "openai" && ok && desc != "" {
				add(t, name)
			} else {
				add(f, name)
			}
			continue
		}
		name, _ := t["name"].(string)
		add(t, name)
	}
	return out
}

func bridge(r pluginapi.RequestInterceptRequest, body obj, a *attempt, exactScope, scope digest, startPolicyGen uint64, inflightFull bool) []byte {
	if !inflightFull {
		for _, t := range candidateTools(body, r.SourceFormat) {
			origVal, hadDescKey := t["description"]
			desc, ok := origVal.(string)
			// CPA omits null descriptions when translating to Claude.
			if (!ok && origVal != nil) || t["defer_loading"] == true {
				continue
			}
			var nonce [24]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				break
			}
			suffix := "d]"
			if !ok {
				suffix = "n]"
			}
			token := ticketPrefix + hex.EncodeToString(nonce[:]) + suffix
			t["description"] = desc + token
			out, err := json.Marshal(body)
			restoreDesc := func() {
				if hadDescKey {
					t["description"] = origVal
				} else {
					delete(t, "description")
				}
			}
			if err != nil || len(out) > maxRequestBytes {
				restoreDesc()
				break
			}
			now := time.Now()
			mu.Lock()
			if policyGen != startPolicyGen || a.ruleGen <= authInvalidGen[a.authID] || !matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel) {
				mu.Unlock()
				restoreDesc()
				return nil
			}
			if len(active) >= maxActiveAttempts {
				traceLocked(r.RequestID, "inflight_limit")
				mu.Unlock()
				restoreDesc()
				inflightFull = true
				break
			}
			if maxExp := now.Add(limit.Timeout); a.expires.After(maxExp) {
				a.expires = maxExp
			}
			ticketsIssued.Add(1)
			a.link = &translation{exactScope: exactScope, scope: scope, token: token, source: r.SourceFormat, target: r.ToFormat}
			setActiveLocked(r.RequestID, a)
			traceLocked(r.RequestID, "translation_pending")
			mu.Unlock()
			return out
		}
	}

	// Safety net for tool-less or inflight-saturated cross-protocol requests:
	// scrub known-foreign / revoked / strict-unverified signatures across ALL supported
	// downstream protocols (claude, gemini, openai chat, openai-response / codex) before CPA translates.
	mu.Lock()
	if policyGen != startPolicyGen || a.ruleGen <= authInvalidGen[a.authID] || !matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel) {
		mu.Unlock()
		return nil
	}
	fbMode := currentCfg.CrossProtocolFallback
	now := time.Now()
	var scrubbed, unwrapped bool
	switch r.SourceFormat {
	case targetFormatClaude:
		if r.ToFormat == targetFormatGemini {
			scrubbed = scrubForeignClaudeForGeminiLocked(body, a.authID, a.model, a.requestedModel, fbMode, now)
		}
	case targetFormatGemini:
		if r.ToFormat == targetFormatClaude {
			scrubbed = scrubForeignGeminiForClaudeLocked(body, a.authID, a.model, a.requestedModel, fbMode, now)
		}
	case "openai":
		scrubbed = scrubForeignOpenAIChatLocked(body, a.authID, r.ToFormat, a.model, a.requestedModel, fbMode, now)
	case "openai-response", "codex":
		scrubbed, unwrapped = scrubForeignResponsesLocked(body, a.authID, r.ToFormat, a.model, a.requestedModel, fbMode, now)
	}
	if unwrapped {
		traceLocked(r.RequestID, "cache_hit_pool")
		traceLocked(r.RequestID, "restored")
	}
	if scrubbed {
		traceLocked(r.RequestID, "cross_protocol_fallback")
	} else if !unwrapped && !inflightFull {
		traceLocked(r.RequestID, "no_function_tool")
	}
	mu.Unlock()

	var trackedDigests []digest
	switch r.SourceFormat {
	case targetFormatClaude:
		trackedDigests = extractClaudeBodySignatureDigests(body)
	case targetFormatGemini:
		trackedDigests = extractGeminiBodySignatureDigests(body)
	case "openai":
		trackedDigests = extractOpenAIChatSignatureDigests(body)
	case "openai-response", "codex":
		trackedDigests = extractResponsesSignatureDigests(body)
	}
	recordPendingSentSigs(r.RequestID, a.authID, r.ToFormat, a.model, a.requestedModel, trackedDigests, now)

	if scrubbed || unwrapped {
		out, err := json.Marshal(body)
		if err == nil && len(out) <= maxRequestBytes {
			return out
		}
	}
	return nil
}

func stripTicketFromTools(body obj, toFormat string) string {
	tools, _ := body["tools"].([]any)
	var token string
	stripObj := func(t obj) {
		if t == nil {
			return
		}
		desc, _ := t["description"].(string)
		if match := ticketPattern.FindString(desc); match != "" {
			token = match
			t["description"] = ticketPattern.ReplaceAllString(desc, "")
			if strings.HasSuffix(match, "n]") && t["description"] == "" {
				delete(t, "description")
			}
		}
	}
	if toFormat == targetFormatGemini {
		for _, item := range tools {
			t, _ := item.(obj)
			for _, key := range []string{"functionDeclarations", "function_declarations"} {
				if ds, ok := t[key].([]any); ok {
					for _, d := range ds {
						if f, ok := d.(obj); ok {
							stripObj(f)
						}
					}
				}
			}
		}
		return token
	}
	for _, item := range tools {
		t, _ := item.(obj)
		stripObj(t)
	}
	return token
}

// testHookAfterNormalizePlan is nil in production; tests may set it to deterministically
// exercise a policyGen change between normalize()'s two mutex acquisitions.
var testHookAfterNormalizePlan func()

func normalize(r pluginapi.RequestTransformRequest) []byte {
	if !isSupportedTargetFormat(r.ToFormat) || r.FromFormat == r.ToFormat {
		return nil
	}
	var body obj
	if !bytes.Contains(r.Body, ticketPrefixBytes) || !decode(r.Body, &body) {
		return nil
	}
	token := stripTicketFromTools(body, r.ToFormat)
	if token == "" {
		return nil
	}

	mu.Lock()
	id, ok := byToken[token]
	if !ok {
		mu.Unlock()
		clean, _ := json.Marshal(body)
		return clean
	}
	a := active[id]
	if a == nil || a.link == nil || a.link.source != r.FromFormat || a.link.target != r.ToFormat {
		mu.Unlock()
		clean, _ := json.Marshal(body)
		return clean
	}
	now := time.Now()
	if !now.Before(a.expires) {
		traceLocked(id, "capture_expired")
		deleteActiveLocked(id)
		mu.Unlock()
		clean, _ := json.Marshal(body)
		return clean
	}
	if len(r.Body)-len(token) > maxRequestBytes {
		deleteActiveLocked(id)
		mu.Unlock()
		clean, _ := json.Marshal(body)
		return clean
	}
	callerKey := a.callerKey
	exactScope := a.link.exactScope
	scope := a.link.scope
	authID := a.authID
	model := a.model
	reqModel := a.requestedModel
	startPolicyGen := policyGen
	alreadyNormalized := a.link.normalized
	fbMode := currentCfg.CrossProtocolFallback
	scrubbedClaude := false
	unwrappedClaude := false
	if r.ToFormat == targetFormatClaude {
		scrubbedClaude, unwrappedClaude = scrubForeignClaudeForTargetLocked(body, authID, model, reqModel, fbMode, now)
	}
	mu.Unlock()

	if r.ToFormat == targetFormatGemini {
		plan := prepareGeminiReplay(body, callerKey, exactScope, scope)
		cleanTicketOrig, _ := marshalJSONCompact(body)
		if testHookAfterNormalizePlan != nil {
			testHookAfterNormalizePlan()
		}

		mu.Lock()
		if policyGen != startPolicyGen {
			// P1-R07: Policy changed while hashing; skip old replay, but still scrub under latest policy!
			if matchesRequestWithAliasesLocked(rules, authID, model, reqModel) && plan.valid {
				scrubPatches := buildGeminiPureScrubPatchesLocked(plan.contents, authID, model, reqModel, currentCfg.CrossProtocolFallback, time.Now())
				mu.Unlock()
				if len(scrubPatches) > 0 {
					if out, _, didFallback := marshalGeminiWithScrubFallback(cleanTicketOrig, body, plan.contents, scrubPatches); didFallback && out != nil {
						recordPendingSentSigs(id, authID, targetFormatGemini, model, reqModel, extractGeminiBodySignatureDigests(body), time.Now())
						trace(id, "cross_protocol_fallback")
						return out
					}
				}
				recordPendingSentSigs(id, authID, targetFormatGemini, model, reqModel, extractGeminiBodySignatureDigests(body), time.Now())
				return cleanTicketOrig
			}
			mu.Unlock()
			return cleanTicketOrig
		}
		a = active[id]
		if a == nil || a.link == nil || a.link.token != token || a.link.source != r.FromFormat || a.link.target != r.ToFormat || a.ruleGen <= authInvalidGen[a.authID] || !matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel) {
			mu.Unlock()
			return cleanTicketOrig
		}
		recordMetrics := !alreadyNormalized && !a.link.normalized
		markNormalizedLocked(a)
		if recordMetrics {
			traceLocked(id, "translated")
		}
		if !plan.valid {
			deleteActiveLocked(id)
			mu.Unlock()
			return cleanTicketOrig
		}
		patches, miss, _, _ := lookupGeminiMatchesLocked(id, a.authID, a.model, a.requestedModel, currentCfg.CrossProtocolFallback, plan, time.Now(), recordMetrics)
		if miss && recordMetrics {
			if len(saved) == 0 {
				traceLocked(id, "cache_miss_empty")
			} else {
				traceLocked(id, "cache_miss")
			}
		}
		a.prefix = plan.prefix
		a.historyHash = plan.historyHash
		a.crossSeq = plan.crossSeq
		mu.Unlock()

		if len(patches) > 0 {
			out, didRestore, didFallback := marshalGeminiWithScrubFallback(cleanTicketOrig, body, plan.contents, patches)
			recordPendingSentSigs(id, authID, targetFormatGemini, model, reqModel, extractGeminiBodySignatureDigests(body), time.Now())
			if out != nil {
				if recordMetrics {
					if didRestore {
						trace(id, "restored")
					}
					if didFallback {
						trace(id, "cross_protocol_fallback")
					}
				}
				return out
			}
		}
		recordPendingSentSigs(id, authID, targetFormatGemini, model, reqModel, extractGeminiBodySignatureDigests(body), time.Now())
		return cleanTicketOrig
	}

	// Claude target normalization: hash conversation history outside mu, then briefly lock.
	plan := prepareReplay(body, callerKey, exactScope, scope)
	cleanTicketOrig, _ := json.Marshal(body)

	mu.Lock()
	if policyGen != startPolicyGen {
		curFB := currentCfg.CrossProtocolFallback
		stillMatches := matchesRequestWithAliasesLocked(rules, authID, model, reqModel)
		if stillMatches {
			sc, uw := scrubForeignClaudeForTargetLocked(body, authID, model, reqModel, curFB, time.Now())
			if sc {
				scrubbedClaude = true
			}
			if uw {
				unwrappedClaude = true
			}
		}
		mu.Unlock()
		injected := false
		if stillMatches {
			injected = applyClaudeGeminiFallback(body, model, reqModel, curFB, nil)
		}
		recordPendingSentSigs(id, authID, targetFormatClaude, model, reqModel, extractClaudeBodySignatureDigests(body), time.Now())
		if scrubbedClaude || unwrappedClaude || injected {
			if unwrappedClaude {
				trace(id, "cache_hit_pool")
				trace(id, "restored")
			}
			if scrubbedClaude || injected {
				trace(id, "cross_protocol_fallback")
			}
			if out, err := json.Marshal(body); err == nil && len(out) <= maxRequestBytes {
				return out
			}
		}
		return cleanTicketOrig
	}
	a = active[id]
	if a == nil || a.link == nil || a.link.token != token || a.link.source != r.FromFormat || a.link.target != r.ToFormat || a.ruleGen <= authInvalidGen[a.authID] || !matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel) {
		mu.Unlock()
		return cleanTicketOrig
	}
	fbMode = currentCfg.CrossProtocolFallback
	recordMetrics := !alreadyNormalized && !a.link.normalized
	markNormalizedLocked(a)
	if recordMetrics {
		traceLocked(id, "translated")
	}
	if !plan.valid {
		deleteActiveLocked(id)
		mu.Unlock()
		injected := applyClaudeGeminiFallback(body, model, reqModel, fbMode, nil)
		recordPendingSentSigs(id, authID, targetFormatClaude, model, reqModel, extractClaudeBodySignatureDigests(body), time.Now())
		if scrubbedClaude || unwrappedClaude || injected {
			if recordMetrics {
				if unwrappedClaude {
					trace(id, "cache_hit_pool")
					trace(id, "restored")
				}
				if scrubbedClaude || injected {
					trace(id, "cross_protocol_fallback")
				}
			}
			if out, err := json.Marshal(body); err == nil && len(out) <= maxRequestBytes {
				return out
			}
		}
		return cleanTicketOrig
	}
	allowCross := fbMode != fallbackModeOff && isGeminiBackedClaudeTarget(model, reqModel)
	matched, crossThoughts, miss := lookupReplayMatchesLocked(id, a.authID, a.model, a.requestedModel, plan, allowCross, time.Now(), recordMetrics)
	if miss && recordMetrics {
		if len(saved) == 0 {
			traceLocked(id, "cache_miss_empty")
		} else {
			traceLocked(id, "cache_miss")
		}
	}
	a.prefix = plan.prefix
	a.crossSeq = plan.crossSeq
	mu.Unlock()

	didRestore := len(matched) > 0 && applyRestores(plan.msgs, matched)
	didFallback := applyClaudeGeminiFallback(body, model, reqModel, fbMode, crossThoughts)
	recordPendingSentSigs(id, authID, targetFormatClaude, model, reqModel, extractClaudeBodySignatureDigests(body), time.Now())
	out, err := json.Marshal(body)
	if err != nil || len(out) > maxRequestBytes {
		// Retain scrubbed + bypass-injected ticket-stripped body if restoring pushed payload over maxRequestBytes.
		if len(cleanTicketOrig) > 0 {
			var fbBody obj
			if decode(cleanTicketOrig, &fbBody) && fbBody != nil {
				fbOnly := applyClaudeGeminiFallback(fbBody, model, reqModel, fbMode, nil)
				if scrubbedClaude || unwrappedClaude || fbOnly {
					if fbOut, errFB := json.Marshal(fbBody); errFB == nil && len(fbOut) <= maxRequestBytes {
						recordPendingSentSigs(id, authID, targetFormatClaude, model, reqModel, extractClaudeBodySignatureDigests(fbBody), time.Now())
						if recordMetrics {
							if unwrappedClaude {
								trace(id, "cache_hit_pool")
								trace(id, "restored")
							}
							if scrubbedClaude || fbOnly {
								trace(id, "cross_protocol_fallback")
							}
						}
						return fbOut
					}
				}
			}
		}
		if recordMetrics {
			if unwrappedClaude {
				trace(id, "cache_hit_pool")
				trace(id, "restored")
			}
			if scrubbedClaude || didFallback {
				trace(id, "cross_protocol_fallback")
			}
		}
		return cleanTicketOrig
	}
	if recordMetrics {
		if unwrappedClaude {
			trace(id, "cache_hit_pool")
		}
		if didRestore || unwrappedClaude {
			trace(id, "restored")
		}
		if scrubbedClaude || didFallback {
			trace(id, "cross_protocol_fallback")
		}
	}
	return out
}

func observeRaw(raw []byte) error {
	if activeTranslated.Load() == 0 {
		return nil
	}
	parsed, ok := scanResponseTransform(raw)
	if ok {
		if !isSupportedTargetFormat(parsed.fromFormat) || parsed.toFormat == parsed.fromFormat {
			return nil
		}
		if len(parsed.bodyB64) == 0 {
			return nil
		}
		// Reject non-data Claude SSE lines by decoding only a tiny prefix before touching OriginalRequest.
		// Gemini translated streams pass raw JSON frames and [DONE] without a "data:" prefix.
		if parsed.fromFormat == targetFormatClaude && parsed.stream && !b64StartsWithDataPrefix(parsed.bodyB64) {
			return nil
		}
		if len(parsed.origB64) == 0 || base64.StdEncoding.DecodedLen(len(parsed.origB64)) > maxRequestBytes+4 {
			return nil
		}
		token := extractTicketFromB64(parsed.origB64)
		if token == "" {
			return nil
		}
		// Verify token ownership and per-response size limit BEFORE decoding the full Body.
		estLen := base64.StdEncoding.DecodedLen(len(parsed.bodyB64))
		mu.Lock()
		id, exists := byToken[token]
		a := active[id]
		if !exists || a == nil || a.link == nil || !a.link.normalized || a.link.source != parsed.toFormat || a.link.target != parsed.fromFormat {
			mu.Unlock()
			return nil
		}
		if estLen > limit.responseBytes()+4 {
			rejectCaptureLocked(id, a, estLen)
			mu.Unlock()
			return nil
		}
		mu.Unlock()

		body := make([]byte, estLen)
		n, err := base64.StdEncoding.Decode(body, parsed.bodyB64)
		if err != nil {
			return errBadResponseTransform
		}
		observeByToken(token, parsed.fromFormat, parsed.toFormat, parsed.stream, body[:n])
		return nil
	}
	// Fallback to standard JSON decoding if envelope has unusual escapes or structure.
	var r pluginapi.ResponseTransformRequest
	if json.Unmarshal(raw, &r) != nil {
		return errBadResponseTransform
	}
	observe(r)
	return nil
}

func b64StartsWithDataPrefix(bodyB64 []byte) bool {
	headLen := min(len(bodyB64), 32)
	headLen -= headLen % 4
	if headLen == 0 {
		return false
	}
	var head [32]byte
	n, err := base64.StdEncoding.Decode(head[:], bodyB64[:headLen])
	if err != nil {
		return true // Let full decoder/fallback handle unexpected encoding.
	}
	trimmed := bytes.TrimLeft(head[:n], " \t\r\n")
	if len(trimmed) == 0 {
		// All leading decoded bytes were whitespace; allow full decode if body continues.
		return len(bodyB64) > headLen
	}
	if len(trimmed) < len("data:") && len(bodyB64) > headLen {
		return bytes.HasPrefix([]byte("data:"), trimmed)
	}
	return bytes.HasPrefix(trimmed, []byte("data:"))
}

var errBadResponseTransform = &badInputError{"bad response transform"}

type badInputError struct{ msg string }

func (e *badInputError) Error() string { return e.msg }

func observe(r pluginapi.ResponseTransformRequest) {
	if !isSupportedTargetFormat(r.FromFormat) || r.ToFormat == r.FromFormat {
		return
	}
	if activeTranslated.Load() == 0 || len(r.OriginalRequest) > maxRequestBytes {
		return
	}
	if r.FromFormat == targetFormatClaude && r.Stream && !bytes.HasPrefix(bytes.TrimSpace(r.Body), []byte("data:")) {
		return
	}
	token := string(ticketPattern.Find(r.OriginalRequest))
	if token == "" {
		return
	}
	observeByToken(token, r.FromFormat, r.ToFormat, r.Stream, r.Body)
}

func observeByToken(token, fromFormat, toFormat string, stream bool, body []byte) {
	var b []byte
	isAggregatedSSE := false
	if fromFormat == targetFormatClaude {
		if stream {
			trimmed := bytes.TrimSpace(body)
			if !bytes.HasPrefix(trimmed, []byte("data:")) {
				return
			}
			b = append(bytes.Clone(trimmed), '\n', '\n')
		} else {
			b = body
			// ClaudeExecutor streams upstream even for non-streaming translated clients
			// and passes the aggregated SSE payload into TranslateNonStream.
			if !json.Valid(b) {
				isAggregatedSSE = true
				b = append(bytes.Clone(b), '\n', '\n')
			}
		}
	} else {
		// Gemini translated responses: stream passes raw JSON frames or [DONE], non-stream passes raw JSON.
		b = body
	}

	mu.Lock()
	id, ok := byToken[token]
	if !ok {
		mu.Unlock()
		return
	}
	a := active[id]
	if a == nil || a.link == nil || !a.link.normalized || a.link.source != toFormat || a.link.target != fromFormat {
		mu.Unlock()
		return
	}
	effectiveStream := stream
	if isAggregatedSSE && !a.stream {
		a.stream = true
		effectiveStream = true
	}
	res := consumeLocked(id, a, b, effectiveStream)
	if !stream && !res.finished {
		deleteActiveLocked(id)
	}
	mu.Unlock()

	if res.finished {
		finalizeAttemptCapture(id, res, b, effectiveStream)
	}
}

type scannedResponseTransform struct {
	fromFormat string
	toFormat   string
	stream     bool
	origB64    []byte
	bodyB64    []byte
}

// scanResponseTransform extracts only the fields observe needs from a CPA
// pluginapi.ResponseTransformRequest JSON envelope without walking or base64-decoding
// megabyte-scale OriginalRequest / TranslatedRequest strings byte by byte.
func scanResponseTransform(raw []byte) (scannedResponseTransform, bool) {
	var out scannedResponseTransform
	i := skipWS(raw, 0)
	if i >= len(raw) || raw[i] != '{' {
		return out, false
	}
	i = skipWS(raw, i+1)
	if i < len(raw) && raw[i] == '}' {
		return out, true
	}
	for i < len(raw) {
		if raw[i] != '"' {
			return out, false
		}
		keyStart := i + 1
		keyEnd := bytes.IndexByte(raw[keyStart:], '"')
		if keyEnd < 0 {
			return out, false
		}
		key := raw[keyStart : keyStart+keyEnd]
		if bytes.IndexByte(key, '\\') >= 0 {
			return out, false
		}
		i = skipWS(raw, keyStart+keyEnd+1)
		if i >= len(raw) || raw[i] != ':' {
			return out, false
		}
		i = skipWS(raw, i+1)
		if i >= len(raw) {
			return out, false
		}

		switch raw[i] {
		case '"':
			valStart := i + 1
			relEnd := bytes.IndexByte(raw[valStart:], '"')
			if relEnd < 0 {
				return out, false
			}
			val := raw[valStart : valStart+relEnd]
			if bytes.IndexByte(val, '\\') >= 0 {
				return out, false
			}
			switch string(key) {
			case "FromFormat":
				out.fromFormat = string(val)
			case "ToFormat":
				out.toFormat = string(val)
			case "OriginalRequest":
				out.origB64 = val
			case "Body":
				out.bodyB64 = val
			}
			i = valStart + relEnd + 1
		case 't':
			if i+4 > len(raw) || string(raw[i:i+4]) != "true" {
				return out, false
			}
			if string(key) == "Stream" {
				out.stream = true
			}
			i += 4
		case 'f':
			if i+5 > len(raw) || string(raw[i:i+5]) != "false" {
				return out, false
			}
			i += 5
		case 'n':
			if i+4 > len(raw) || string(raw[i:i+4]) != "null" {
				return out, false
			}
			i += 4
		default:
			return out, false
		}

		i = skipWS(raw, i)
		if i >= len(raw) {
			return out, false
		}
		if raw[i] == ',' {
			i = skipWS(raw, i+1)
			continue
		}
		if raw[i] == '}' {
			if skipWS(raw, i+1) != len(raw) {
				return out, false
			}
			return out, true
		}
		return out, false
	}
	return out, false
}

func skipWS(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

// extractTicketFromB64 locates the 82-byte [rsc:...] ticket inside Base64-encoded
// OriginalRequest bytes by scanning for the 3 phase-aligned Base64 prefixes and decoding
// only a tiny <=128-byte window around the match.
func extractTicketFromB64(origB64 []byte) string {
	for _, needle := range ticketB64Needles {
		search := origB64
		offset := 0
		for len(search) >= len(needle) {
			idx := bytes.Index(search, needle)
			if idx < 0 {
				break
			}
			pos := offset + idx
			if pos%4 == 0 {
				winStart := pos - 4
				if winStart < 0 {
					winStart = 0
				}
				winEnd := pos + 124
				if winEnd > len(origB64) {
					winEnd = len(origB64)
				}
				winEnd -= (winEnd - winStart) % 4
				if winEnd > winStart {
					var buf [128]byte
					if n, err := base64.StdEncoding.Decode(buf[:], origB64[winStart:winEnd]); err == nil {
						if match := ticketPattern.Find(buf[:n]); len(match) > 0 {
							return string(match)
						}
					}
				}
			}
			offset = pos + 1
			search = origB64[offset:]
		}
	}
	return ""
}
