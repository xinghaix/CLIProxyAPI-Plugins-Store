package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type obj = map[string]any
type digest = [32]byte

const (
	// Separate budgets for retained SSE parser buffers and encoded signed blocks.
	retainedBudget      = 32 << 20
	maxActiveAttempts   = 64
	maxSavedEntries     = 512
	maxByTurnEntries    = maxSavedEntries * 2
	maxCallerByTurn     = maxSavedEntries
	maxRequestBytes     = 4 << 20
	recentEventsCap     = 120
	recentRuleMissCap   = 32
	maxPendingSentSigs  = 256
	maxAliasAuthBuckets = 64
	maxAliasesPerAuth   = 128
	maxAliasesPerModel  = 8
)

type attempt struct {
	link           *translation
	stream         bool
	targetFormat   string
	authID         string
	model          string
	requestedModel string
	callerKey      digest
	scope          digest
	exactScope     digest
	prefix         digest
	historyHash    digest
	cacheGen       uint64
	ruleGen        uint64
	expires        time.Time
	rawBytes       int
	sse            *sseParser
	geminiSSE      *geminiStreamParser
}

type entry struct {
	expires        time.Time
	signed         []byte
	sigDigests     []digest
	seq            uint64
	authID         string
	model          string
	requestedModel string
	targetFormat   string
	callerKey      digest
	turnKey        digest
}

type sentSigTrack struct {
	authID         string
	targetFormat   string
	model          string
	requestedModel string
	digests        []digest
	expires        time.Time
}

type ruleMissRecord struct {
	AuthIndex      string `json:"auth_index"`
	Model          string `json:"model"`
	RequestedModel string `json:"requested_model,omitempty"`
	SourceFormat   string `json:"source_format"`
	ToFormat       string `json:"to_format"`
	Count          uint64 `json:"count"`
	LastSeenMs     int64  `json:"last_seen_ms"`
}

func (e entry) retainedBytes() int {
	return cap(e.signed) + cap(e.sigDigests)*sha256.Size
}

type turnSlot struct {
	callerKey digest
	prefixKey digest
	ambiguous bool
	evicted   bool
	expires   time.Time
}

type diagEvent struct {
	TimestampMs int64  `json:"ts_ms"`
	RequestHash string `json:"request"`
	Event       string `json:"event"`
}

var (
	mu                         sync.Mutex
	active                     map[string]*attempt
	byToken                    map[string]string
	saved                      map[digest]entry
	byTurn                     map[digest]turnSlot
	sigOwner                   map[digest]sigOwnerRecord
	revokedSig                 map[digest]sigOwnerRecord
	pendingSentSigs            map[string]sentSigTrack
	recentRuleMisses           map[string]*ruleMissRecord
	learnedAliases             map[string]map[string][]string
	scopeBlockedUntil          map[digest]time.Time
	globalFallbackBlockedUntil time.Time
	savedBytes                 int
	lruSeq                     uint64
	configGen                  uint64
	policyGen                  uint64
	cacheGen                   uint64
	ruleGen                    uint64
	authInvalidGen             map[string]uint64
	rules                      ruleSet
	currentCfg                 config
	configured                 bool
	diagnostics                bool
	limit                      limits
	startedAt                  = time.Now().UTC()
	reconfigAt                 = startedAt
	eventCounts                map[string]uint64
	recentEvents               []diagEvent
	recentCursor               int
	recentFull                 bool

	// Lock-free fast-path counters kept strictly in sync with active under mu.
	activeTotal           atomic.Int32
	activeTranslated      atomic.Int32
	activeDirectStream    atomic.Int32
	activeDirectNonStream atomic.Int32
	ticketsIssued         atomic.Int64
)

func init() {
	active = map[string]*attempt{}
	byToken = map[string]string{}
	saved = map[digest]entry{}
	byTurn = map[digest]turnSlot{}
	sigOwner = map[digest]sigOwnerRecord{}
	revokedSig = map[digest]sigOwnerRecord{}
	pendingSentSigs = map[string]sentSigTrack{}
	recentRuleMisses = map[string]*ruleMissRecord{}
	learnedAliases = map[string]map[string][]string{}
	scopeBlockedUntil = map[digest]time.Time{}
	authInvalidGen = map[string]uint64{}
	ruleGen = 1
	eventCounts = map[string]uint64{}
	recentEvents = make([]diagEvent, recentEventsCap)
	limit = defaultLimits()
}

func requestDigestHex(id string) string {
	d := sha256.Sum256([]byte(id))
	return hex.EncodeToString(d[:6])
}

// Called under mu; records only constant event names and a request correlation digest.
func traceLocked(id, event string) {
	if eventCounts == nil {
		eventCounts = map[string]uint64{}
	}
	eventCounts[event]++
	reqHex := requestDigestHex(id)
	if len(recentEvents) == recentEventsCap {
		recentEvents[recentCursor] = diagEvent{
			TimestampMs: time.Now().UnixMilli(),
			RequestHash: reqHex,
			Event:       event,
		}
		recentCursor++
		if recentCursor >= recentEventsCap {
			recentCursor = 0
			recentFull = true
		}
	}
	if diagnostics {
		log.Printf("relay-signature-compat request=%s event=%s", reqHex, event)
	}
}

func trace(id, event string) {
	mu.Lock()
	traceLocked(id, event)
	mu.Unlock()
}

func adjustAttemptCountersLocked(a *attempt, delta int32) {
	if a == nil {
		return
	}
	activeTotal.Add(delta)
	if a.link != nil {
		if a.link.normalized {
			activeTranslated.Add(delta)
		}
		return
	}
	if a.stream {
		activeDirectStream.Add(delta)
	} else {
		activeDirectNonStream.Add(delta)
	}
}

func setActiveLocked(id string, a *attempt) {
	if _, ok := active[id]; ok {
		deleteActiveLocked(id)
	}
	active[id] = a
	if a.link != nil && a.link.token != "" {
		byToken[a.link.token] = id
	}
	adjustAttemptCountersLocked(a, 1)
}

func deleteActiveLocked(id string) *attempt {
	a, ok := active[id]
	if !ok {
		return nil
	}
	delete(active, id)
	if a.link != nil && a.link.token != "" {
		if owner, exists := byToken[a.link.token]; exists && owner == id {
			delete(byToken, a.link.token)
		}
	}
	adjustAttemptCountersLocked(a, -1)
	return a
}

func markNormalizedLocked(a *attempt) {
	if a == nil || a.link == nil || a.link.normalized {
		return
	}
	a.link.normalized = true
	activeTranslated.Add(1)
}

func reset(next ruleSet, cfg config) {
	mu.Lock()
	stopProvenanceTimerLocked()
	mu.Unlock()
	provFlushWg.Wait()
	enabled, storePath, pathErr := resolveProvenanceStorage(cfg)
	mu.Lock()
	resetLocked(next, cfg, true)
	resetProvenanceRuntimeLocked(enabled, storePath)
	if pathErr != nil {
		provLastError = sanitizeStoreError(pathErr)
		traceLocked("", "provenance_load_error")
	}
	gen := configGen
	maxProvExp := time.Now().Add(limit.effectiveProvenanceTTL())
	mu.Unlock()
	if enabled && storePath != "" {
		loadAndMergeProvenanceFromDisk(storePath, gen, next, maxProvExp)
	}
}

func shutdownReset() {
	mu.Lock()
	provStopping = true
	stopProvenanceTimerLocked()
	shouldFlush := provEnabled && provPath != "" && provDirty
	mu.Unlock()

	provFlushWg.Wait()
	if shouldFlush {
		_, _, _, _ = flushProvenanceSnapshot("shutdown")
	}

	mu.Lock()
	resetLocked(nil, config{}, false)
	resetProvenanceRuntimeLocked(false, "")
	provStopping = false
	mu.Unlock()
}

func resetLocked(next ruleSet, cfg config, isConfigured bool) {
	configGen++
	policyGen++
	cacheGen++
	ruleGen++
	authInvalidGen = map[string]uint64{}
	rules = next
	if cfg.Limits.KiB > 0 {
		limit = cfg.Limits
	} else {
		limit = defaultLimits()
		cfg.Limits = limit
	}
	currentCfg = cloneConfig(cfg)
	configured = isConfigured
	diagnostics = cfg.Diagnostics
	active = map[string]*attempt{}
	byToken = map[string]string{}
	saved = map[digest]entry{}
	byTurn = map[digest]turnSlot{}
	sigOwner = map[digest]sigOwnerRecord{}
	revokedSig = map[digest]sigOwnerRecord{}
	pendingSentSigs = map[string]sentSigTrack{}
	recentRuleMisses = map[string]*ruleMissRecord{}
	learnedAliases = map[string]map[string][]string{}
	scopeBlockedUntil = map[digest]time.Time{}
	globalFallbackBlockedUntil = time.Time{}
	savedBytes = 0
	activeTotal.Store(0)
	activeTranslated.Store(0)
	activeDirectStream.Store(0)
	activeDirectNonStream.Store(0)
	reconfigAt = time.Now().UTC()
}

// reconfigure applies hot config reloads without wiping cached signatures or killing
// in-flight captures for unchanged/still-matching rules. CPA invokes MethodPluginReconfigure
// on every config.yaml change (even unrelated keys/models/other plugins).
func reconfigure(next ruleSet, cfg config) {
	mu.Lock()
	if cfg.Limits.KiB <= 0 {
		cfg.Limits = defaultLimits()
	}
	if !configured {
		mu.Unlock()
		reset(next, cfg)
		return
	}
	if configEqual(currentCfg, cfg) {
		eventCounts["reconfigure_noop"]++
		mu.Unlock()
		return
	}
	newEnabled, newPath, pathErr := resolveProvenanceStorage(cfg)
	prevEnabled, prevPath := provEnabled, provPath
	policyGen++
	narrowed := narrowedAuthIndexes(currentCfg, cfg)
	if len(narrowed) > 0 {
		ruleGen++
		for _, authID := range narrowed {
			authInvalidGen[authID] = ruleGen
		}
		if len(authInvalidGen) > maxByTurnEntries {
			// Bound historical invalidation map; bump floor via cacheGen only on extreme churn.
			cacheGen++
			authInvalidGen = map[string]uint64{}
		}
	}
	rules = next
	currentCfg = cloneConfig(cfg)
	diagnostics = cfg.Diagnostics
	limit = cfg.Limits
	reconfigAt = time.Now().UTC()
	now := time.Now()
	sweepExpiredLocked("", now)
	maxSaveExp := now.Add(limit.TTL)
	maxProvExp := now.Add(limit.effectiveProvenanceTTL())
	maxActExp := now.Add(limit.Timeout)
	// Prune cached signatures whose rule was removed (preserving bounded eviction tombstones
	// in byTurn), and clamp live expiries if cache-ttl was shortened.
	var toEvict []digest
	for k, v := range saved {
		if !matchesRequestWithAliasesLocked(next, v.authID, v.model, v.requestedModel) {
			toEvict = append(toEvict, k)
		} else if v.expires.After(maxSaveExp) {
			v.expires = maxSaveExp
			saved[k] = v
		}
	}
	for _, k := range toEvict {
		evictSavedLocked(k, now)
	}
	// Clamp ordinary live byTurn pointers to shortened TTL without shortening ambiguity/evicted tombstones.
	for k, s := range byTurn {
		if !s.ambiguous && !s.evicted && s.expires.After(maxSaveExp) {
			s.expires = maxSaveExp
			byTurn[k] = s
		}
	}
	pruneMap := func(m map[digest]sigOwnerRecord) bool {
		changed := false
		for k, rec := range m {
			prevLen := len(rec.owners)
			kept := rec.owners[:0]
			for _, own := range rec.owners {
				if !matchesRequestWithAliasesLocked(next, own.authID, own.model, own.requestedModel) {
					changed = true
					continue
				}
				if own.expires.After(maxProvExp) {
					own.expires = maxProvExp
					changed = true
				}
				kept = append(kept, own)
			}
			if len(kept) == 0 {
				delete(m, k)
				if prevLen > 0 {
					changed = true
				}
			} else {
				rec.owners = kept
				m[k] = rec
			}
		}
		return changed
	}
	sigOwnerChanged := pruneMap(sigOwner)
	if pruneMap(revokedSig) {
		sigOwnerChanged = true
	}
	for k, miss := range recentRuleMisses {
		if matchesRequestWithAliasesLocked(next, miss.AuthIndex, miss.Model, miss.RequestedModel) {
			delete(recentRuleMisses, k)
		}
	}
	// Apply updated provenance persistence configuration.
	provEnabled = newEnabled
	provPath = newPath
	if !newEnabled {
		stopProvenanceTimerLocked()
	}
	if pathErr != nil {
		provLastError = sanitizeStoreError(pathErr)
		traceLocked("", "provenance_load_error")
	} else if !newEnabled {
		provLastError = ""
	}
	needLoad := newEnabled && newPath != "" && (!prevEnabled || prevPath != newPath)
	if sigOwnerChanged || (newEnabled && newPath != "" && prevPath != newPath && (len(sigOwner) > 0 || len(revokedSig) > 0)) {
		provDirty = true
		provDirtySeq++
	}
	gen := configGen
	// Cancel in-flight captures whose rule was removed, advance ruleGen on still-matching
	// attempts so narrowed-sibling patterns never wrongly reject them, and clamp deadlines.
	var cancelIDs []string
	for id, a := range active {
		if !matchesRequestWithAliasesLocked(next, a.authID, a.model, a.requestedModel) {
			cancelIDs = append(cancelIDs, id)
		} else {
			if len(narrowed) > 0 && a.ruleGen <= authInvalidGen[a.authID] {
				a.ruleGen = ruleGen + 1
			}
			if a.expires.After(maxActExp) {
				a.expires = maxActExp
			}
		}
	}
	for _, id := range cancelIDs {
		deleteActiveLocked(id)
	}
	if len(narrowed) > 0 {
		// Advance ruleGen past authInvalidGen so newly started attempts for any re-added rule succeed.
		ruleGen++
	}
	traceLocked("", "reconfigured")
	mu.Unlock()

	if needLoad {
		loadAndMergeProvenanceFromDisk(newPath, gen, next, maxProvExp)
	}
	if newEnabled && newPath != "" && sigOwnerChanged {
		mu.Lock()
		maybeScheduleProvenanceFlushLocked(time.Now())
		mu.Unlock()
	}
}

func cloneConfig(cfg config) config {
	out := cfg
	if len(cfg.Rules) > 0 {
		out.Rules = make([]rule, len(cfg.Rules))
		for i, r := range cfg.Rules {
			out.Rules[i] = rule{
				Indexes: append([]string(nil), r.Indexes...),
				Models:  append([]string(nil), r.Models...),
			}
		}
	}
	return out
}

func (l limits) responseBytes() int { return int(l.KiB) << 10 }

func hash(v any) digest { b, _ := json.Marshal(v); return sha256.Sum256(b) }

// Single-pass strict JSON decoder rejecting trailing tokens.
func decode(b []byte, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(v) != nil {
		return false
	}
	var extra any
	return dec.Decode(&extra) == io.EOF
}

func deleteSavedLocked(k digest) {
	v, ok := saved[k]
	if !ok {
		return
	}
	delete(saved, k)
	if slot, hasTurn := byTurn[v.turnKey]; hasTurn && !slot.ambiguous && slot.prefixKey == k {
		delete(byTurn, v.turnKey)
	}
	savedBytes -= v.retainedBytes()
	if savedBytes < 0 {
		savedBytes = 0
	}
}

// evictSavedLocked removes an unexpired LRU victim from saved (preserving exact-key
// LRU semantics) while recording a bounded per-caller tombstone in byTurn until
// v.expires so fallback lookup cannot misclassify a later same-turn recapture as unique.
func evictSavedLocked(k digest, now time.Time) {
	v, ok := saved[k]
	if !ok {
		return
	}
	delete(saved, k)
	savedBytes -= v.retainedBytes()
	if savedBytes < 0 {
		savedBytes = 0
	}
	if !now.Before(v.expires) {
		if slot, hasTurn := byTurn[v.turnKey]; hasTurn && !slot.ambiguous && slot.prefixKey == k {
			delete(byTurn, v.turnKey)
		}
		return
	}
	if slot, hasTurn := byTurn[v.turnKey]; hasTurn && slot.ambiguous {
		if v.expires.After(slot.expires) {
			slot.expires = v.expires
			byTurn[v.turnKey] = slot
		}
		return
	}
	if until, blocked := scopeBlockedUntil[v.callerKey]; blocked && !v.expires.After(until) {
		if slot, hasTurn := byTurn[v.turnKey]; hasTurn && !slot.ambiguous && slot.prefixKey == k {
			delete(byTurn, v.turnKey)
		}
		return
	}
	setByTurnLocked(v.turnKey, turnSlot{callerKey: v.callerKey, prefixKey: k, evicted: true, expires: v.expires}, now)
}

func blockScopeFallbackLocked(callerKey digest, exp, now time.Time) {
	if prev, ok := scopeBlockedUntil[callerKey]; ok && !exp.After(prev) {
		return
	}
	if _, ok := scopeBlockedUntil[callerKey]; !ok && len(scopeBlockedUntil) >= maxByTurnEntries {
		var victim digest
		var oldest time.Time
		first := true
		for k, v := range scopeBlockedUntil {
			if first || v.Before(oldest) {
				first = false
				oldest = v
				victim = k
			}
		}
		if !first {
			if now.Before(oldest) && oldest.After(globalFallbackBlockedUntil) {
				globalFallbackBlockedUntil = oldest
			}
			delete(scopeBlockedUntil, victim)
		}
	}
	scopeBlockedUntil[callerKey] = exp
}

func isFallbackBlockedLocked(callerKey digest, now time.Time) bool {
	if now.Before(globalFallbackBlockedUntil) {
		return true
	}
	if until, blocked := scopeBlockedUntil[callerKey]; blocked {
		if !now.Before(until) {
			delete(scopeBlockedUntil, callerKey)
		} else {
			return true
		}
	}
	return false
}

func setByTurnLocked(turnKey digest, slot turnSlot, now time.Time) {
	if _, exists := byTurn[turnKey]; !exists {
		callerCount := 0
		for _, v := range byTurn {
			if v.callerKey == slot.callerKey {
				callerCount++
			}
		}
		if callerCount >= maxCallerByTurn || len(byTurn) >= maxByTurnEntries {
			// Enforce per-caller fair-share cap (<=maxCallerByTurn) first so a single noisy
			// caller cannot fill byTurn and starve unrelated callers' fallback recovery.
			var victim digest
			var oldest time.Time
			found := false
			pick := func(sameCallerOnly, protected bool) {
				for k, v := range byTurn {
					if sameCallerOnly && v.callerKey != slot.callerKey {
						continue
					}
					if (v.ambiguous || v.evicted) != protected {
						continue
					}
					if !found || v.expires.Before(oldest) {
						found = true
						oldest = v.expires
						victim = k
					}
				}
			}
			pick(true, false)
			if !found {
				pick(true, true)
			}
			if !found && callerCount < maxCallerByTurn {
				pick(false, false)
			}
			if !found {
				// Do not evict another caller's protected tombstone; fail closed for the incoming caller instead.
				blockScopeFallbackLocked(slot.callerKey, slot.expires, now)
				return
			}
			v := byTurn[victim]
			delete(byTurn, victim)
			if (v.ambiguous || v.evicted) && now.Before(v.expires) {
				blockScopeFallbackLocked(v.callerKey, v.expires, now)
				// If evicting a tombstone just blocked slot.callerKey, do not install an ordinary
				// live pointer that could outlive the block.
				if v.callerKey == slot.callerKey && !slot.ambiguous && !slot.evicted {
					return
				}
			}
		}
	}
	byTurn[turnKey] = slot
}

func sweepExpiredLocked(id string, now time.Time) {
	for k, v := range active {
		if !now.Before(v.expires) {
			traceLocked(k, "capture_expired")
			deleteActiveLocked(k)
		}
	}
	expired := false
	for k, v := range saved {
		if !now.Before(v.expires) {
			deleteSavedLocked(k)
			if !expired {
				traceLocked(id, "cache_expired")
				expired = true
			} else {
				eventCounts["cache_expired"]++
			}
		}
	}
	for k, v := range byTurn {
		if !now.Before(v.expires) {
			delete(byTurn, k)
		}
	}
	for k, exp := range scopeBlockedUntil {
		if !now.Before(exp) {
			delete(scopeBlockedUntil, k)
		}
	}
	sigOwnerPruned := false
	for k, rec := range sigOwner {
		prevLen := len(rec.owners)
		rec.owners = pruneExpiredOwners(rec.owners, now)
		if len(rec.owners) != prevLen {
			sigOwnerPruned = true
		}
		if len(rec.owners) == 0 {
			delete(sigOwner, k)
		} else {
			sigOwner[k] = rec
		}
	}
	for k, rec := range revokedSig {
		prevLen := len(rec.owners)
		rec.owners = pruneExpiredOwners(rec.owners, now)
		if len(rec.owners) != prevLen {
			sigOwnerPruned = true
		}
		if len(rec.owners) == 0 {
			delete(revokedSig, k)
		} else {
			revokedSig[k] = rec
		}
	}
	for k, tr := range pendingSentSigs {
		if !now.Before(tr.expires) {
			delete(pendingSentSigs, k)
		}
	}
	if sigOwnerPruned {
		provDirty = true
		provDirtySeq++
	}
}

func recordPendingSentSigs(requestID, authID, targetFormat, model, requestedModel string, digests []digest, now time.Time) {
	if requestID == "" || authID == "" || !isSupportedTargetFormat(targetFormat) || len(digests) == 0 {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if pendingSentSigs == nil {
		pendingSentSigs = map[string]sentSigTrack{}
	}
	if len(pendingSentSigs) >= maxPendingSentSigs {
		for k, tr := range pendingSentSigs {
			if !now.Before(tr.expires) {
				delete(pendingSentSigs, k)
			}
		}
		if len(pendingSentSigs) >= maxPendingSentSigs {
			var oldestKey string
			var oldestExp time.Time
			for k, tr := range pendingSentSigs {
				if oldestKey == "" || tr.expires.Before(oldestExp) {
					oldestKey = k
					oldestExp = tr.expires
				}
			}
			if oldestKey != "" {
				delete(pendingSentSigs, oldestKey)
			}
		}
	}
	timeout := limit.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	pendingSentSigs[requestID] = sentSigTrack{
		authID:         authID,
		targetFormat:   targetFormat,
		model:          model,
		requestedModel: requestedModel,
		digests:        digests,
		expires:        now.Add(timeout),
	}
}

func recordObservedAliasLocked(authID, model, requestedModel string) {
	model = strings.TrimSpace(model)
	req := strings.TrimSpace(requestedModel)
	if authID == "" || model == "" || req == "" || req == model {
		return
	}
	if learnedAliases == nil {
		learnedAliases = map[string]map[string][]string{}
	}
	byModel := learnedAliases[authID]
	if byModel == nil {
		if len(learnedAliases) >= maxAliasAuthBuckets {
			return
		}
		byModel = map[string][]string{}
		learnedAliases[authID] = byModel
	}
	aliases := byModel[model]
	if len(aliases) == 0 && len(byModel) >= maxAliasesPerAuth {
		return
	}
	for _, existing := range aliases {
		if existing == req {
			return
		}
	}
	if len(aliases) >= maxAliasesPerModel {
		copy(aliases, aliases[1:])
		aliases[len(aliases)-1] = req
		byModel[model] = aliases
		return
	}
	byModel[model] = append(aliases, req)
}

// matchesRequestWithAliasesLocked checks whether targetRules matches (id, model, requestedModel),
// including any previously observed pre-alias name for (id, model). This allows rules configured
// on an alias to cover both aliased and direct canonical requests (and share one cache bucket),
// without falsely matching unrelated unmapped models.
func matchesRequestWithAliasesLocked(targetRules ruleSet, id, model, requestedModel string) bool {
	if targetRules.matchesRequest(id, model, requestedModel) {
		return true
	}
	if id == "" || strings.TrimSpace(model) == "" {
		return false
	}
	if byModel := learnedAliases[id]; byModel != nil {
		for _, alias := range byModel[model] {
			if targetRules.matches(id, alias) {
				return true
			}
		}
	}
	return false
}

func recordRuleMissLocked(authID, model, requestedModel, sourceFormat, toFormat string, now time.Time) {
	if authID == "" || model == "" {
		return
	}
	if recentRuleMisses == nil {
		recentRuleMisses = map[string]*ruleMissRecord{}
	}
	reqModel := strings.TrimSpace(requestedModel)
	if reqModel == model {
		reqModel = ""
	}
	key := authID + "\x00" + model + "\x00" + reqModel + "\x00" + sourceFormat + "\x00" + toFormat
	if rec, ok := recentRuleMisses[key]; ok {
		rec.Count++
		rec.LastSeenMs = now.UnixMilli()
		return
	}
	if len(recentRuleMisses) >= recentRuleMissCap {
		var victim string
		var oldest int64
		for k, rec := range recentRuleMisses {
			if victim == "" || rec.LastSeenMs < oldest {
				victim = k
				oldest = rec.LastSeenMs
			}
		}
		if victim != "" {
			delete(recentRuleMisses, victim)
		}
	}
	recentRuleMisses[key] = &ruleMissRecord{
		AuthIndex:      authID,
		Model:          model,
		RequestedModel: reqModel,
		SourceFormat:   sourceFormat,
		ToFormat:       toFormat,
		Count:          1,
		LastSeenMs:     now.UnixMilli(),
	}
}

func activeRetainedBytesLocked(exclude *attempt) int {
	total := 0
	for _, other := range active {
		if other == exclude {
			continue
		}
		if other.sse != nil {
			total += other.sse.retainedBytes()
		}
		if other.geminiSSE != nil {
			total += other.geminiSSE.retainedBytes()
		}
	}
	return total
}

func after(r pluginapi.RequestInterceptRequest) []byte {
	id, _ := r.Metadata["selected_auth_index"].(string)

	mu.Lock()
	deleteActiveLocked(r.RequestID)
	delete(pendingSentSigs, r.RequestID)
	recordObservedAliasLocked(id, r.Model, r.RequestedModel)
	if !matchesRequestWithAliasesLocked(rules, id, r.Model, r.RequestedModel) {
		// Quietly skip unrelated channels (e.g. Codex/OpenAI)
		// and count_tokens probes so they do not flood diagnostic events.
		if isSupportedTargetFormat(r.ToFormat) && r.Metadata["_count_tokens_operation"] != true {
			traceLocked(r.RequestID, "rule_miss")
			recordRuleMissLocked(id, r.Model, r.RequestedModel, r.SourceFormat, r.ToFormat, time.Now())
		}
		mu.Unlock()
		return nil
	}

	reason := ""
	switch {
	case r.Metadata["_count_tokens_operation"] == true:
		reason = "ineligible_count_tokens"
	case !isSupportedTargetFormat(r.ToFormat):
		reason = "ineligible_target_format"
	case r.RequestID == "":
		reason = "ineligible_request_id"
	case r.CallerScope == "":
		reason = "ineligible_caller_scope"
	case len(r.Body) > maxRequestBytes:
		reason = "ineligible_body_size"
	}
	if reason != "" {
		traceLocked(r.RequestID, reason)
		mu.Unlock()
		return nil
	}
	traceLocked(r.RequestID, "rule_hit")
	now := time.Now()
	sweepExpiredLocked(r.RequestID, now)
	curPolicyGen := policyGen
	curCacheGen := cacheGen
	curRuleGen := ruleGen
	curTimeout := limit.Timeout
	inflightFull := len(active) >= maxActiveAttempts
	if inflightFull {
		traceLocked(r.RequestID, "inflight_limit")
	}
	mu.Unlock()

	// Decode and hash outside the global mutex so concurrent streams never stall.
	var body obj
	if !decode(r.Body, &body) || body == nil {
		return nil
	}
	callerKey := hash(r.CallerScope)
	// turnScope preserves strict SourceFormat isolation for drifted/compacted byTurn fallback.
	// exactScope omits r.SourceFormat and r.RequestedModel so switching downstream client
	// protocols or aliases on the exact same upstream conversation seamlessly hits exact replay cache.
	turnScope := hash([]any{id, r.ToFormat, r.Model, r.CallerScope, r.SourceFormat, body["metadata"]})
	exactScope := hash([]any{id, r.ToFormat, r.Model, r.CallerScope, body["metadata"]})
	a := &attempt{
		stream:         r.Stream,
		targetFormat:   r.ToFormat,
		authID:         id,
		model:          r.Model,
		requestedModel: strings.TrimSpace(r.RequestedModel),
		callerKey:      callerKey,
		scope:          turnScope,
		exactScope:     exactScope,
		cacheGen:       curCacheGen,
		ruleGen:        curRuleGen,
		expires:        now.Add(curTimeout),
	}

	if r.SourceFormat != r.ToFormat {
		return bridge(r, body, a, exactScope, turnScope, curPolicyGen, inflightFull)
	}
	if r.ToFormat == targetFormatGemini {
		return replayGeminiDirect(r.RequestID, r.Body, body, a, callerKey, exactScope, turnScope, curPolicyGen)
	}
	return replayDirect(r.RequestID, body, a, callerKey, exactScope, turnScope, curPolicyGen)
}

type replayCandidate struct {
	msgIdx  int
	prefix  digest
	turnKey digest
}

type replayPlan struct {
	callerKey  digest
	scope      digest
	prefix     digest
	candidates []replayCandidate
	msgs       []any
	valid      bool
}

// needsSignatureReplay reports whether an assistant turn carries at least one
// tool_use block and does not already include a thinking/redacted_thinking block.
// Plain-text assistant turns and already-signed turns are never cached for replay
// and must not produce false cache_miss diagnostics.
func needsSignatureReplay(content any) bool {
	blocks, ok := content.([]any)
	if !ok {
		return false
	}
	hasTool := false
	for _, raw := range blocks {
		b, _ := raw.(obj)
		switch b["type"] {
		case "thinking", "redacted_thinking":
			return false
		case "tool_use":
			hasTool = true
		}
	}
	return hasTool
}

func prepareReplay(body obj, callerKey, exactScope, turnScope digest) replayPlan {
	msgs, ok := body["messages"].([]any)
	if !ok {
		return replayPlan{}
	}
	prefix := hash([]any{exactScope, body["metadata"], stable(body["system"]), stable(body["tools"])})
	var cands []replayCandidate
	for i, raw := range msgs {
		m, ok := raw.(obj)
		if !ok {
			return replayPlan{}
		}
		keyMsg := maps.Clone(m)
		keyMsg["content"] = stable(m["content"])
		prefix = hash([]any{prefix, keyMsg})
		if m["role"] == "assistant" && i+1 < len(msgs) && needsSignatureReplay(m["content"]) {
			turnKey := hash([]any{turnScope, obj{"role": "assistant", "content": keyMsg["content"]}})
			cands = append(cands, replayCandidate{msgIdx: i, prefix: prefix, turnKey: turnKey})
		}
	}
	return replayPlan{callerKey: callerKey, scope: turnScope, prefix: prefix, candidates: cands, msgs: msgs, valid: true}
}

type matchedRestore struct {
	msgIdx int
	raw    []byte
}

func lookupReplayMatchesLocked(requestID string, plan replayPlan, now time.Time, recordMetrics bool) ([]matchedRestore, bool) {
	var matched []matchedRestore
	miss := false
	fallbackBlocked := isFallbackBlockedLocked(plan.callerKey, now)
	// Count per-turnKey frequency within this request so a repeated visible assistant turn
	// cannot ambiguously reuse (or amplify) a single byTurn fallback entry across positions.
	var turnFreq map[digest]int
	if !fallbackBlocked && len(plan.candidates) > 1 {
		turnFreq = make(map[digest]int, len(plan.candidates))
		for _, c := range plan.candidates {
			turnFreq[c.turnKey]++
		}
	}
	restoredBytes := 0
	tracedHit := false
	tracedTurnHit := false
	for _, cand := range plan.candidates {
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
		if !ok && !fallbackBlocked && turnFreq[cand.turnKey] <= 1 {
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
		if ok && v.targetFormat != "" && v.targetFormat != targetFormatClaude {
			ok = false
		}
		if !ok {
			miss = true
			continue
		}
		m, _ := plan.msgs[cand.msgIdx].(obj)
		next, _ := plan.msgs[cand.msgIdx+1].(obj)
		blocks, _ := m["content"].([]any)
		if next["role"] != "user" || len(blocks) == 0 {
			continue
		}
		results, _ := next["content"].([]any)
		if complete(blocks, results) {
			if restoredBytes+len(v.signed) > maxRequestBytes {
				if recordMetrics {
					traceLocked(requestID, "ineligible_body_size")
				}
				continue
			}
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
				renewSigOwnerDigestsLocked(v.sigDigests, v.authID, targetFormatClaude, v.model, now.Add(limit.effectiveProvenanceTTL()), now)
			}
			saved[hitKey] = v
			matched = append(matched, matchedRestore{msgIdx: cand.msgIdx, raw: v.signed})
		} else if recordMetrics {
			traceLocked(requestID, "result_mismatch")
		}
	}
	return matched, miss
}

func applyRestores(msgs []any, matched []matchedRestore) bool {
	changed := false
	for _, item := range matched {
		m, _ := msgs[item.msgIdx].(obj)
		blocks, _ := m["content"].([]any)
		var signed []any
		if !decode(item.raw, &signed) {
			continue
		}
		m["content"] = append(signed, blocks...)
		changed = true
	}
	return changed
}

func replayDirect(requestID string, body obj, a *attempt, callerKey, exactScope, turnScope digest, startPolicyGen uint64) []byte {
	now := time.Now()
	mu.Lock()
	if policyGen != startPolicyGen || a.ruleGen <= authInvalidGen[a.authID] {
		if matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel) {
			scrubbed := scrubForeignClaudeLocked(body, a.authID, a.model, currentCfg.CrossProtocolFallback, now)
			mu.Unlock()
			recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractClaudeBodySignatureDigests(body), now)
			if scrubbed {
				trace(requestID, "cross_protocol_fallback")
				if out, err := json.Marshal(body); err == nil && len(out) <= maxRequestBytes {
					return out
				}
			}
			return nil
		}
		mu.Unlock()
		return nil
	}
	if !matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel) {
		mu.Unlock()
		return nil
	}
	scrubbedForeign := scrubForeignClaudeLocked(body, a.authID, a.model, currentCfg.CrossProtocolFallback, now)
	mu.Unlock()

	var scrubbedOrig []byte
	if scrubbedForeign {
		scrubbedOrig, _ = json.Marshal(body)
	}

	plan := prepareReplay(body, callerKey, exactScope, turnScope)
	if !plan.valid {
		recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractClaudeBodySignatureDigests(body), now)
		if scrubbedForeign && len(scrubbedOrig) > 0 && len(scrubbedOrig) <= maxRequestBytes {
			trace(requestID, "cross_protocol_fallback")
			return scrubbedOrig
		}
		return nil
	}
	now = time.Now()
	mu.Lock()
	if policyGen != startPolicyGen || a.ruleGen <= authInvalidGen[a.authID] {
		if matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel) {
			if scrubForeignClaudeLocked(body, a.authID, a.model, currentCfg.CrossProtocolFallback, now) {
				scrubbedForeign = true
			}
		}
		mu.Unlock()
		recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractClaudeBodySignatureDigests(body), now)
		if scrubbedForeign {
			trace(requestID, "cross_protocol_fallback")
			if out, err := json.Marshal(body); err == nil && len(out) <= maxRequestBytes {
				return out
			}
		}
		return nil
	}
	if !matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel) {
		mu.Unlock()
		return nil
	}
	matched, miss := lookupReplayMatchesLocked(requestID, plan, now, true)
	if miss {
		if len(saved) == 0 {
			traceLocked(requestID, "cache_miss_empty")
		} else {
			traceLocked(requestID, "cache_miss")
		}
	}
	a.prefix = plan.prefix
	if maxExp := now.Add(limit.Timeout); a.expires.After(maxExp) {
		a.expires = maxExp
	}
	if len(active) < maxActiveAttempts {
		setActiveLocked(requestID, a)
	}
	mu.Unlock()

	didRestore := len(matched) > 0 && applyRestores(plan.msgs, matched)
	recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractClaudeBodySignatureDigests(body), now)
	if !didRestore && !scrubbedForeign {
		return nil
	}
	out, err := json.Marshal(body)
	if err != nil || len(out) > maxRequestBytes {
		if scrubbedForeign && len(scrubbedOrig) > 0 && len(scrubbedOrig) <= maxRequestBytes {
			trace(requestID, "cross_protocol_fallback")
			return scrubbedOrig
		}
		return nil
	}
	if didRestore {
		trace(requestID, "restored")
	}
	if scrubbedForeign {
		trace(requestID, "cross_protocol_fallback")
	}
	return out
}

// Cache placement can move between turns. Never strip fields inside tool inputs.
func stable(v any) any {
	blocks, ok := v.([]any)
	if !ok {
		return v
	}
	merged := make([]any, 0, len(blocks))
	for _, b := range blocks {
		m, ok := b.(obj)
		if !ok {
			merged = append(merged, b)
			continue
		}
		// SDKs may omit the default direct caller when rebuilding tool history.
		caller, _ := m["caller"].(obj)
		direct := m["type"] == "tool_use" && len(caller) == 1 && caller["type"] == "direct"
		cur := m
		if _, has := m["cache_control"]; has || direct {
			c := maps.Clone(m)
			delete(c, "cache_control")
			if direct {
				delete(c, "caller")
			}
			cur = c
		}
		// CPA OpenAI Chat / Responses translators merge consecutive plain text
		// blocks and drop whitespace-only text blocks on round-trip.
		if cur["type"] == "text" && len(cur) == 2 {
			if txt, ok := cur["text"].(string); ok {
				if n := len(merged); n > 0 {
					if prev, ok := merged[n-1].(obj); ok && prev["type"] == "text" && len(prev) == 2 {
						if prevTxt, ok := prev["text"].(string); ok {
							c := maps.Clone(prev)
							c["text"] = prevTxt + txt
							merged[n-1] = c
							continue
						}
					}
				}
			}
		}
		merged = append(merged, cur)
	}
	out := make([]any, 0, len(merged))
	for _, b := range merged {
		if m, ok := b.(obj); ok && m["type"] == "text" && len(m) == 2 {
			if txt, ok := m["text"].(string); ok && strings.TrimSpace(txt) == "" {
				continue
			}
		}
		out = append(out, b)
	}
	return out
}

func complete(blocks, results []any) bool {
	pending := map[string]bool{}
	for _, raw := range blocks {
		b, _ := raw.(obj)
		if b["type"] == "tool_use" {
			id, _ := b["id"].(string)
			if id == "" || pending[id] {
				return false
			}
			pending[id] = true
		}
	}
	if len(pending) == 0 {
		return false
	}
	for _, raw := range results {
		b, _ := raw.(obj)
		if b["type"] == "tool_result" {
			id, _ := b["tool_use_id"].(string)
			if !pending[id] {
				return false
			}
			delete(pending, id)
		}
	}
	return len(pending) == 0
}

func chunk(id string, b []byte) { capture(id, b, true) }

type consumeResult struct {
	finished       bool
	targetFormat   string
	authID         string
	model          string
	requestedModel string
	callerKey      digest
	scope          digest
	prefix         digest
	historyHash    digest
	blocks         []any
	finishReason   string
	hasPartialArgs bool
	curGen         uint64
	startRuleGen   uint64
	ttl            time.Duration
}

func capture(id string, b []byte, stream bool) {
	if stream {
		if activeDirectStream.Load() == 0 {
			return
		}
	} else if activeDirectNonStream.Load() == 0 {
		return
	}
	mu.Lock()
	a := active[id]
	if a == nil || a.link != nil {
		mu.Unlock()
		return
	}
	res := consumeLocked(id, a, b, stream)
	mu.Unlock()
	if res.finished {
		finalizeAttemptCapture(id, res, b, stream)
	}
}

func completeRequest(id string) {
	completeRequestWithStatus(id, 0, "")
}

func completeRequestWithStatus(id string, statusCode int, errText string) {
	var res consumeResult
	now := time.Now()
	mu.Lock()
	if tr, hasTracked := pendingSentSigs[id]; hasTracked {
		delete(pendingSentSigs, id)
		if isSignatureRejectionError(statusCode, errText) && len(tr.digests) > 0 {
			revExp := now.Add(limit.effectiveProvenanceTTL())
			if revokeSigDigestsLocked(tr.digests, tr.authID, tr.targetFormat, tr.model, tr.requestedModel, revExp, now) > 0 {
				traceLocked(id, "signature_revoked")
			}
		}
	}
	a := active[id]
	if a != nil && a.targetFormat == targetFormatGemini && a.stream && a.geminiSSE != nil && a.geminiSSE.sawFinish {
		if !now.Before(a.expires) {
			traceLocked(id, "capture_timeout")
		} else if len(bytes.TrimSpace(a.geminiSSE.pending)) == 0 {
			res = consumeResult{
				finished:       true,
				targetFormat:   targetFormatGemini,
				authID:         a.authID,
				model:          a.model,
				requestedModel: a.requestedModel,
				callerKey:      a.callerKey,
				scope:          a.scope,
				prefix:         a.prefix,
				historyHash:    a.historyHash,
				blocks:         a.geminiSSE.materializeParts(),
				finishReason:   a.geminiSSE.finishReason,
				hasPartialArgs: a.geminiSSE.hasPartialArgs,
				curGen:         a.cacheGen,
				startRuleGen:   a.ruleGen,
				ttl:            limit.TTL,
			}
		}
	}
	deleteActiveLocked(id)
	mu.Unlock()
	if res.finished {
		finalizeAttemptCapture(id, res, nil, true)
	}
}

func finalizeAttemptCapture(id string, res consumeResult, rawNonStream []byte, stream bool) {
	if res.targetFormat == targetFormatGemini {
		finalizeGeminiCapture(id, res.authID, res.model, res.requestedModel, res.callerKey, res.scope, res.prefix, res.historyHash, res.blocks, res.finishReason, res.hasPartialArgs, rawNonStream, stream, res.curGen, res.startRuleGen, res.ttl)
		return
	}
	finalizeCaptureWithAlias(id, res.authID, res.model, res.requestedModel, res.callerKey, res.scope, res.prefix, res.blocks, rawNonStream, stream, res.curGen, res.startRuleGen, res.ttl)
}

func rejectCaptureLocked(id string, a *attempt, n int) bool {
	switch {
	case !time.Now().Before(a.expires):
		traceLocked(id, "capture_timeout")
	case n > limit.responseBytes()-a.rawBytes:
		traceLocked(id, "capture_oversize")
	default:
		return false
	}
	deleteActiveLocked(id)
	return true
}

// consumeLocked processes one chunk or non-stream response under mu.
// When finished is true, active[id] has already been removed and caller must call finalizeAttemptCapture outside mu.
func consumeLocked(id string, a *attempt, b []byte, stream bool) consumeResult {
	if a.stream != stream {
		return consumeResult{}
	}
	if rejectCaptureLocked(id, a, len(b)) {
		return consumeResult{}
	}
	a.rawBytes += len(b)
	var blocks []any
	var finishReason string
	var hasPartialArgs bool
	if stream {
		available := retainedBudget - activeRetainedBytesLocked(a)
		if a.targetFormat == targetFormatGemini {
			if a.geminiSSE == nil {
				a.geminiSSE = &geminiStreamParser{}
			}
			done, aborted, budgetExceeded := a.geminiSSE.feed(b, available, limit.responseBytes())
			if budgetExceeded {
				deleteActiveLocked(id)
				traceLocked(id, "capture_budget")
				return consumeResult{}
			}
			if aborted {
				deleteActiveLocked(id)
				traceLocked(id, "no_signed_tool")
				return consumeResult{}
			}
			if !done {
				return consumeResult{}
			}
			blocks = a.geminiSSE.materializeParts()
			finishReason = a.geminiSSE.finishReason
			hasPartialArgs = a.geminiSSE.hasPartialArgs
		} else {
			if a.sse == nil {
				a.sse = &sseParser{}
			}
			done, aborted, budgetExceeded := a.sse.feed(b, available, limit.responseBytes())
			if budgetExceeded {
				deleteActiveLocked(id)
				traceLocked(id, "capture_budget")
				return consumeResult{}
			}
			if aborted {
				deleteActiveLocked(id)
				traceLocked(id, "no_signed_tool")
				return consumeResult{}
			}
			if !done {
				return consumeResult{}
			}
			blocks = a.sse.blocks
		}
	}
	res := consumeResult{
		finished:       true,
		targetFormat:   a.targetFormat,
		authID:         a.authID,
		model:          a.model,
		requestedModel: a.requestedModel,
		callerKey:      a.callerKey,
		scope:          a.scope,
		prefix:         a.prefix,
		historyHash:    a.historyHash,
		blocks:         blocks,
		finishReason:   finishReason,
		hasPartialArgs: hasPartialArgs,
		curGen:         a.cacheGen,
		startRuleGen:   a.ruleGen,
		ttl:            limit.TTL,
	}
	deleteActiveLocked(id)
	return res
}

func finalizeCapture(id, authID, model string, callerKey, scope, prefix digest, blocks []any, rawNonStream []byte, stream bool, startCacheGen, startRuleGen uint64, ttl time.Duration) {
	finalizeCaptureWithAlias(id, authID, model, "", callerKey, scope, prefix, blocks, rawNonStream, stream, startCacheGen, startRuleGen, ttl)
}

func finalizeCaptureWithAlias(id, authID, model, requestedModel string, callerKey, scope, prefix digest, blocks []any, rawNonStream []byte, stream bool, startCacheGen, startRuleGen uint64, ttl time.Duration) {
	allBlocks := blocks
	isToolStop := stream
	if !stream {
		var msg struct {
			Type, Role string
			Stop       string `json:"stop_reason"`
			Content    []any
		}
		if decode(rawNonStream, &msg) && msg.Type == "message" && msg.Role == "assistant" {
			allBlocks = msg.Content
			isToolStop = msg.Stop == "tool_use"
		} else {
			allBlocks = nil
		}
	}

	// P1-01: Record provenance for ANY completed Claude thinking response (including
	// non-tool end_turn replies) so auto cross-protocol switch to Vertex recognizes them.
	allSigs := extractClaudeSignatures(allBlocks)
	var signed, visible []any
	if isToolStop {
		signed, visible = split(allBlocks)
	}
	if len(signed) == 0 {
		if len(allSigs) > 0 {
			mu.Lock()
			if cacheGen == startCacheGen && startRuleGen > authInvalidGen[authID] && matchesRequestWithAliasesLocked(rules, authID, model, requestedModel) {
				now := time.Now()
				if limit.TTL > 0 && limit.TTL < ttl {
					ttl = limit.TTL
				}
				sweepExpiredLocked(id, now)
				recordSigOwnerWithAliasLocked(allSigs, authID, targetFormatClaude, model, requestedModel, now.Add(limit.effectiveProvenanceTTL()), now)
				traceLocked(id, "provenance_recorded")
			}
			mu.Unlock()
			return
		}
		trace(id, "no_signed_tool")
		return
	}
	visibleMsg := obj{"role": "assistant", "content": stable(visible)}
	key := hash([]any{prefix, visibleMsg})
	turnKey := hash([]any{scope, visibleMsg})
	raw, err := json.Marshal(signed)
	if err != nil {
		trace(id, "cache_full")
		return
	}
	sigs := extractClaudeSignatures(signed)
	savedDigests := sigDigests(sigs)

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
	recordSigOwnerWithAliasLocked(sigs, authID, targetFormatClaude, model, requestedModel, provExp, now)
	storeSavedEntryLocked(id, authID, model, requestedModel, targetFormatClaude, callerKey, key, turnKey, raw, savedDigests, exp, now)
}

func storeSavedEntryLocked(id, authID, model, requestedModel, targetFormat string, callerKey, key, turnKey digest, raw []byte, digests []digest, exp, now time.Time) {
	hasTurnKey := turnKey != (digest{})
	var existingSlot turnSlot
	var hasTurnSlot bool
	if hasTurnKey {
		existingSlot, hasTurnSlot = byTurn[turnKey]
	}
	// Exact-prefix cache keeps live-key ambiguity & LRU semantics so duplicate captures
	// fail closed cleanly and reclaim savedBytes.
	if _, exists := saved[key]; exists {
		deleteSavedLocked(key)
		if hasTurnKey {
			later := exp
			if hasTurnSlot && existingSlot.expires.After(later) {
				later = existingSlot.expires
			}
			if hasTurnSlot {
				byTurn[turnKey] = turnSlot{callerKey: callerKey, ambiguous: true, expires: later}
			} else if !isFallbackBlockedLocked(callerKey, now) {
				setByTurnLocked(turnKey, turnSlot{callerKey: callerKey, ambiguous: true, expires: later}, now)
			} else {
				blockScopeFallbackLocked(callerKey, later, now)
			}
		}
		traceLocked(id, "ambiguous")
		return
	}
	nextEntry := entry{
		expires:        exp,
		signed:         raw,
		sigDigests:     digests,
		authID:         authID,
		model:          model,
		requestedModel: requestedModel,
		targetFormat:   targetFormat,
		callerKey:      callerKey,
		turnKey:        turnKey,
	}
	entrySize := nextEntry.retainedBytes()
	if entrySize > retainedBudget {
		traceLocked(id, "cache_full")
		return
	}
	// Detect same-turnKey conflicts BEFORE LRU eviction so evicting a conflicting victim
	// cannot erase its byTurn pointer and make the new entry appear unambiguous for fallback.
	conflictExp := exp
	hasConflict := false
	if hasTurnKey {
		for k, v := range saved {
			if k != key && v.turnKey == turnKey {
				hasConflict = true
				if v.expires.After(conflictExp) {
					conflictExp = v.expires
				}
			}
		}
		if hasTurnSlot {
			if existingSlot.expires.After(conflictExp) {
				conflictExp = existingSlot.expires
			}
			if existingSlot.ambiguous || existingSlot.evicted || existingSlot.prefixKey != key {
				hasConflict = true
			}
		}
	}
	// Evict least-recently-used entries instead of failing with a cache_full cliff under long TTLs.
	evicted := false
	for len(saved) >= maxSavedEntries || savedBytes+entrySize > retainedBudget {
		var victim digest
		var minSeq uint64
		first := true
		for k, v := range saved {
			if first || v.seq < minSeq {
				first = false
				minSeq = v.seq
				victim = k
			}
		}
		if first {
			traceLocked(id, "cache_full")
			return
		}
		evictSavedLocked(victim, now)
		evicted = true
	}
	if evicted {
		traceLocked(id, "cache_evicted")
	}
	lruSeq++
	nextEntry.seq = lruSeq
	saved[key] = nextEntry
	savedBytes += entrySize
	if hasTurnKey {
		// Skip writing new ordinary byTurn pointers while this caller's fallback is failed-closed,
		// but ALWAYS invalidate any existing conflicting live pointer in place (or extend the block).
		fallbackBlocked := isFallbackBlockedLocked(callerKey, now)
		if hasConflict {
			if _, exists := byTurn[turnKey]; exists {
				byTurn[turnKey] = turnSlot{callerKey: callerKey, ambiguous: true, expires: conflictExp}
			} else if !fallbackBlocked {
				setByTurnLocked(turnKey, turnSlot{callerKey: callerKey, ambiguous: true, expires: conflictExp}, now)
			} else {
				blockScopeFallbackLocked(callerKey, conflictExp, now)
			}
			traceLocked(id, "ambiguous")
		} else if !fallbackBlocked {
			setByTurnLocked(turnKey, turnSlot{callerKey: callerKey, prefixKey: key, expires: exp}, now)
		}
	}
	traceLocked(id, "captured")
}

func split(blocks []any) ([]any, []any) {
	tools := map[string]bool{}
	var signed []any
	n := 0
	for i, raw := range blocks {
		b, _ := raw.(obj)
		switch b["type"] {
		case "thinking":
			sig, _ := b["signature"].(string)
			rawThinking, hasThinking := b["thinking"]
			if hasThinking {
				if _, ok := rawThinking.(string); !ok {
					return nil, nil
				}
			}
			if sig == "" || i != n {
				return nil, nil
			}
			if !hasThinking {
				c := maps.Clone(b)
				c["thinking"] = ""
				signed = append(signed, c)
			} else {
				signed = append(signed, b)
			}
			n++
		case "text":
			if _, ok := b["text"].(string); !ok {
				return nil, nil
			}
		case "tool_use":
			id, _ := b["id"].(string)
			name, _ := b["name"].(string)
			args, _ := b["input"].(obj)
			if id == "" || name == "" || args == nil || tools[id] {
				return nil, nil
			}
			tools[id] = true
		default:
			return nil, nil
		}
	}
	if len(tools) == 0 {
		return nil, nil
	}
	return signed[:n:n], blocks[n:]
}

// Incremental Anthropic SSE parser with immediate early bailout on non-thinking responses
// and strict memory accounting against retainedBudget.
type sseParser struct {
	pending       []byte
	started       bool
	blocks        []any
	block         obj
	blockType     string
	thinking      bytes.Buffer
	sig           bytes.Buffer
	text          bytes.Buffer
	input         bytes.Buffer
	tools         map[string]bool
	thinkingCount int
	parsedBytes   int
}

func (p *sseParser) retainedBytes() int {
	return cap(p.pending) + p.parsedBytes + p.thinking.Cap() + p.sig.Cap() + p.text.Cap() + p.input.Cap()
}

func (p *sseParser) appendPending(data []byte, available, maxResp int) bool {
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

func (p *sseParser) feed(chunk []byte, available, maxResp int) (done, aborted, budgetExceeded bool) {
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

func (p *sseParser) processLine(line []byte, available int) (done, aborted, budgetExceeded bool) {
	line = bytes.TrimSpace(line)
	if !bytes.HasPrefix(line, []byte("data:")) {
		return false, false, false
	}
	var e struct {
		Type  string
		Index int
		Block obj `json:"content_block"`
		Delta struct {
			Type, Thinking, Signature, Text string
			Input                           string `json:"partial_json"`
		}
	}
	if !decode(line[5:], &e) {
		return false, true, false
	}
	switch e.Type {
	case "message_start":
		if p.started {
			return false, true, false
		}
		p.started = true
	case "content_block_start":
		if !p.started || p.block != nil || e.Block == nil || e.Index != len(p.blocks) {
			return false, true, false
		}
		typ, _ := e.Block["type"].(string)
		switch typ {
		case "thinking":
			if len(p.blocks) != p.thinkingCount {
				return false, true, false
			}
			if rawThinking, exists := e.Block["thinking"]; exists {
				if _, ok := rawThinking.(string); !ok {
					return false, true, false
				}
			}
		case "text":
			// First block must be thinking; bail out immediately on ordinary text responses.
			if p.thinkingCount == 0 {
				return false, true, false
			}
			if rawText, exists := e.Block["text"]; exists {
				if _, ok := rawText.(string); !ok {
					return false, true, false
				}
			}
		case "tool_use":
			if p.thinkingCount == 0 {
				return false, true, false
			}
			id, _ := e.Block["id"].(string)
			name, _ := e.Block["name"].(string)
			if id == "" || name == "" || p.tools[id] {
				return false, true, false
			}
		default:
			return false, true, false
		}
		p.block = e.Block
		p.blockType = typ
		// Charge the raw start line bytes to account for block maps, IDs, and initial inputs.
		p.parsedBytes += len(line)
		p.thinking.Reset()
		p.sig.Reset()
		p.text.Reset()
		p.input.Reset()
		if s, _ := p.block["thinking"].(string); s != "" {
			p.thinking.WriteString(s)
		}
		if s, _ := p.block["signature"].(string); s != "" {
			p.sig.WriteString(s)
		}
		if s, _ := p.block["text"].(string); s != "" {
			p.text.WriteString(s)
		}
		if p.retainedBytes() > available {
			return false, false, true
		}
	case "content_block_delta":
		if p.block == nil || e.Index != len(p.blocks) {
			return false, true, false
		}
		switch e.Delta.Type {
		case "thinking_delta":
			if p.blockType != "thinking" {
				return false, true, false
			}
			if len(e.Delta.Thinking)+p.retainedBytes() > available {
				return false, false, true
			}
			p.thinking.WriteString(e.Delta.Thinking)
		case "signature_delta":
			if p.blockType != "thinking" {
				return false, true, false
			}
			if len(e.Delta.Signature)+p.retainedBytes() > available {
				return false, false, true
			}
			p.sig.WriteString(e.Delta.Signature)
		case "text_delta":
			if p.blockType != "text" {
				return false, true, false
			}
			if len(e.Delta.Text)+p.retainedBytes() > available {
				return false, false, true
			}
			p.text.WriteString(e.Delta.Text)
		case "input_json_delta":
			if p.blockType != "tool_use" {
				return false, true, false
			}
			if len(e.Delta.Input)+p.retainedBytes() > available {
				return false, false, true
			}
			p.input.WriteString(e.Delta.Input)
		default:
			return false, true, false
		}
		if p.retainedBytes() > available {
			return false, false, true
		}
	case "content_block_stop":
		if p.block == nil || e.Index != len(p.blocks) {
			return false, true, false
		}
		switch p.blockType {
		case "thinking":
			if p.sig.Len() == 0 {
				return false, true, false
			}
			p.block["thinking"] = p.thinking.String()
			p.block["signature"] = p.sig.String()
			p.parsedBytes += p.thinking.Len() + p.sig.Len()
			p.thinkingCount++
			if p.thinking.Cap() > 16<<10 {
				p.thinking = bytes.Buffer{}
			} else {
				p.thinking.Reset()
			}
			if p.sig.Cap() > 16<<10 {
				p.sig = bytes.Buffer{}
			} else {
				p.sig.Reset()
			}
		case "text":
			p.block["text"] = p.text.String()
			p.parsedBytes += p.text.Len()
			if p.text.Cap() > 16<<10 {
				p.text = bytes.Buffer{}
			} else {
				p.text.Reset()
			}
		case "tool_use":
			if p.input.Len() > 0 {
				var args obj
				if !decode(p.input.Bytes(), &args) || args == nil {
					return false, true, false
				}
				p.block["input"] = args
				p.parsedBytes += p.input.Len()
			} else if rawInput, exists := p.block["input"]; !exists || rawInput == nil {
				p.block["input"] = obj{}
			} else if _, ok := rawInput.(obj); !ok {
				return false, true, false
			}
			id, _ := p.block["id"].(string)
			if p.tools == nil {
				p.tools = map[string]bool{}
			}
			p.tools[id] = true
			if p.input.Cap() > 16<<10 {
				p.input = bytes.Buffer{}
			} else {
				p.input.Reset()
			}
		default:
			return false, true, false
		}
		p.blocks = append(p.blocks, p.block)
		p.block = nil
		p.blockType = ""
		if p.retainedBytes() > available {
			return false, false, true
		}
	case "message_stop":
		if p.block != nil || p.thinkingCount == 0 {
			return false, true, false
		}
		return true, false, false
	case "ping", "message_delta":
	default:
		return false, true, false
	}
	return false, false, false
}
