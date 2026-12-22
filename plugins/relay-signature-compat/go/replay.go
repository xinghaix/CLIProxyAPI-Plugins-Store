package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"maps"
	"math"
	"slices"
	"strconv"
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
	crossSeq       digest
	cacheGen       uint64
	ruleGen        uint64
	expires        time.Time
	rawBytes       int
	sse            *sseParser
	geminiSSE      *geminiStreamParser
}

type entryMeta struct {
	scope            digest
	capTools         int
	capHasText       bool
	capTextHash      digest
	capToolNamesHash digest
	capToolArgsHash  digest
}

type entry struct {
	expires          time.Time
	signed           []byte
	sigDigests       []digest
	seq              uint64
	authID           string
	model            string
	requestedModel   string
	targetFormat     string
	callerKey        digest
	scope            digest
	turnKey          digest
	crossSeqKey      digest
	crossTurnKey     digest
	capTools         int
	capHasText       bool
	capTextHash      digest
	capToolNamesHash digest
	capToolArgsHash  digest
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
	byCrossSeq                 map[digest]turnSlot
	byCrossTurn                map[digest]turnSlot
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
	sharedPools                []compiledSharedPool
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

	// Lock-free fast-path counters kept strictly in sync with active / pendingSentSigs under mu.
	activeTotal           atomic.Int32
	activeTranslated      atomic.Int32
	activeDirectStream    atomic.Int32
	activeDirectNonStream atomic.Int32
	pendingSentTotal      atomic.Int32
	ticketsIssued         atomic.Int64
)

func init() {
	active = map[string]*attempt{}
	byToken = map[string]string{}
	saved = map[digest]entry{}
	byTurn = map[digest]turnSlot{}
	byCrossSeq = map[digest]turnSlot{}
	byCrossTurn = map[digest]turnSlot{}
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
	mgmtHub.publish(domainForDiagEvent(event))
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
	mgmtHub.publish(domainCache)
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
	mgmtHub.publish(domainCache)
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
	mgmtHub.notifyShutdown()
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
	sharedPools = compileSharedPools(cfg)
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
	byCrossSeq = map[digest]turnSlot{}
	byCrossTurn = map[digest]turnSlot{}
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
	pendingSentTotal.Store(0)
	reconfigAt = time.Now().UTC()
	if isConfigured {
		mgmtHub.rearm()
		mgmtHub.publish(domainAll)
	}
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
		mgmtHub.rearm()
		eventCounts["reconfigure_noop"]++
		mu.Unlock()
		mgmtHub.publish(domainEvents)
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
	sharedPools = compileSharedPools(cfg)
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
	// Clamp ordinary live byTurn / cross-channel pointers to shortened TTL without shortening ambiguity/evicted tombstones.
	for _, turnMap := range []map[digest]turnSlot{byTurn, byCrossSeq, byCrossTurn} {
		for k, s := range turnMap {
			if !s.ambiguous && !s.evicted && s.expires.After(maxSaveExp) {
				s.expires = maxSaveExp
				turnMap[k] = s
			}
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
	mgmtHub.rearm()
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
				Indexes:    append([]string(nil), r.Indexes...),
				Models:     append([]string(nil), r.Models...),
				SharedPool: r.SharedPool,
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
	if slot, hasSeq := byCrossSeq[v.crossSeqKey]; hasSeq && !slot.ambiguous && slot.prefixKey == k {
		delete(byCrossSeq, v.crossSeqKey)
	}
	if slot, hasCross := byCrossTurn[v.crossTurnKey]; hasCross && !slot.ambiguous && slot.prefixKey == k {
		delete(byCrossTurn, v.crossTurnKey)
	}
	savedBytes -= v.retainedBytes()
	if savedBytes < 0 {
		savedBytes = 0
	}
}

func evictCrossSlotLocked(m map[digest]turnSlot, key, prefixKey, callerKey digest, exp, now time.Time) {
	if key == (digest{}) {
		return
	}
	if !now.Before(exp) {
		if slot, ok := m[key]; ok && !slot.ambiguous && slot.prefixKey == prefixKey {
			delete(m, key)
		}
		return
	}
	if slot, ok := m[key]; ok && slot.ambiguous {
		if exp.After(slot.expires) {
			slot.expires = exp
			m[key] = slot
		}
		return
	}
	setCrossSlotLocked(m, key, turnSlot{callerKey: callerKey, prefixKey: prefixKey, evicted: true, expires: exp})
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
	evictCrossSlotLocked(byCrossSeq, v.crossSeqKey, k, v.callerKey, v.expires, now)
	evictCrossSlotLocked(byCrossTurn, v.crossTurnKey, k, v.callerKey, v.expires, now)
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

// setCrossSlotLocked enforces bounded fair-share capacity on cross-channel thought maps
// without touching same-channel scopeBlockedUntil.
func setCrossSlotLocked(m map[digest]turnSlot, key digest, slot turnSlot) {
	if key == (digest{}) {
		return
	}
	if _, exists := m[key]; !exists {
		callerCount := 0
		for _, v := range m {
			if v.callerKey == slot.callerKey {
				callerCount++
			}
		}
		if callerCount >= maxCallerByTurn || len(m) >= maxByTurnEntries {
			var victim digest
			var oldest time.Time
			found := false
			pick := func(sameCallerOnly, protected bool) {
				for k, v := range m {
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
				return
			}
			delete(m, victim)
		}
	}
	m[key] = slot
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
	for _, turnMap := range []map[digest]turnSlot{byTurn, byCrossSeq, byCrossTurn} {
		for k, v := range turnMap {
			if !now.Before(v.expires) {
				delete(turnMap, k)
			}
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
	pendingSentTotal.Store(int32(len(pendingSentSigs)))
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
	pendingSentTotal.Store(int32(len(pendingSentSigs)))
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
		mgmtHub.publish(domainEvents)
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
	mgmtHub.publish(domainEvents)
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
	pendingSentTotal.Store(int32(len(pendingSentSigs)))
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
	msgIdx        int
	prefix        digest
	turnKey       digest
	crossSeqKey   digest
	crossTurnKey  digest
	hasText       bool
	textHash      digest
	toolNamesHash digest
	toolArgsHash  digest
}

type replayPlan struct {
	callerKey  digest
	scope      digest
	prefix     digest
	crossSeq   digest
	candidates []replayCandidate
	msgs       []any
	valid      bool
}

func isPlaceholderClaudeThinkingBlock(b obj) bool {
	if b == nil || b["type"] != "thinking" {
		return false
	}
	sig, _ := b["signature"].(string)
	trimmed := strings.TrimSpace(sig)
	return trimmed == "" || isGeminiBypassSentinel(trimmed)
}

// needsSignatureReplay reports whether an assistant turn carries at least one
// tool_use block and does not already include a real signed thinking or
// redacted_thinking block. Unsigned compat thinking blocks ("signature":"")
// and Gemini bypass sentinel placeholders remain eligible for cache upgrade.
func needsSignatureReplay(content any) bool {
	blocks, ok := content.([]any)
	if !ok {
		return false
	}
	hasTool := false
	for _, raw := range blocks {
		b, _ := raw.(obj)
		switch b["type"] {
		case "redacted_thinking":
			return false
		case "thinking":
			if !isPlaceholderClaudeThinkingBlock(b) {
				return false
			}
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
	crossSeq := callerKey
	var cands []replayCandidate
	for i, raw := range msgs {
		m, ok := raw.(obj)
		if !ok {
			return replayPlan{}
		}
		keyMsg := maps.Clone(m)
		keyMsg["content"] = stable(m["content"])
		prefix = hash([]any{prefix, keyMsg})
		if m["role"] == "assistant" {
			var cSeq, cTurn, cTextHash, cNamesHash, cArgsHash digest
			var cHasText bool
			if ct := canonicalCrossToolItemsFromClaude(m["content"]); ct.ok {
				crossSeq, cTurn = computeCrossTurnKeys(callerKey, crossSeq, ct.items)
				cSeq = crossSeq
				cHasText = ct.hasText
				cTextHash = ct.textHash
				cNamesHash = ct.toolNamesHash
				cArgsHash = ct.toolArgsHash
			}
			if i+1 < len(msgs) && needsSignatureReplay(m["content"]) {
				turnKey := hash([]any{turnScope, obj{"role": "assistant", "content": keyMsg["content"]}})
				cands = append(cands, replayCandidate{
					msgIdx:        i,
					prefix:        prefix,
					turnKey:       turnKey,
					crossSeqKey:   cSeq,
					crossTurnKey:  cTurn,
					hasText:       cHasText,
					textHash:      cTextHash,
					toolNamesHash: cNamesHash,
					toolArgsHash:  cArgsHash,
				})
			}
		}
	}
	return replayPlan{callerKey: callerKey, scope: turnScope, prefix: prefix, crossSeq: crossSeq, candidates: cands, msgs: msgs, valid: true}
}

type matchedRestore struct {
	msgIdx int
	raw    []byte
}

func poolMatchesRequestWithAliasesLocked(p compiledSharedPool, id, model, requestedModel string) bool {
	if id == "" || strings.TrimSpace(model) == "" {
		return false
	}
	if _, ok := p.indexes[id]; !ok {
		return false
	}
	if p.matchesModel(model) {
		return true
	}
	if rm := strings.TrimSpace(requestedModel); rm != "" && rm != model && p.matchesModel(rm) {
		return true
	}
	if byModel := learnedAliases[id]; byModel != nil {
		for _, alias := range byModel[model] {
			if p.matchesModel(alias) {
				return true
			}
		}
	}
	return false
}

func hasSharedPoolLocked(id, model, requestedModel string) bool {
	for _, p := range sharedPools {
		if poolMatchesRequestWithAliasesLocked(p, id, model, requestedModel) {
			return true
		}
	}
	return false
}

func sameSharedPoolLocked(authA, modelA, reqModelA, authB, modelB, reqModelB string) bool {
	if len(sharedPools) == 0 || authA == "" || authB == "" {
		return false
	}
	for _, p := range sharedPools {
		if poolMatchesRequestWithAliasesLocked(p, authA, modelA, reqModelA) &&
			poolMatchesRequestWithAliasesLocked(p, authB, modelB, reqModelB) {
			return true
		}
	}
	return false
}

func lookupReplayMatchesLocked(requestID, targetAuthID, targetModel, targetReqModel string, plan replayPlan, allowCrossThoughts bool, now time.Time, recordMetrics bool) ([]matchedRestore, map[int]string, bool) {
	var matched []matchedRestore
	var crossThoughts map[int]string
	miss := false
	fallbackBlocked := isFallbackBlockedLocked(plan.callerKey, now)
	allowSharedPool := hasSharedPoolLocked(targetAuthID, targetModel, targetReqModel)
	// Count per-turnKey frequency within this request so a repeated visible assistant turn
	// cannot ambiguously reuse (or amplify) a single byTurn fallback entry across positions.
	var turnFreq map[digest]int
	var crossTurnFreq map[digest]int
	if len(plan.candidates) > 1 {
		if !fallbackBlocked {
			turnFreq = make(map[digest]int, len(plan.candidates))
		}
		crossTurnFreq = make(map[digest]int, len(plan.candidates))
		for _, c := range plan.candidates {
			if turnFreq != nil {
				turnFreq[c.turnKey]++
			}
			if c.crossTurnKey != (digest{}) {
				crossTurnFreq[c.crossTurnKey]++
			}
		}
	}
	restoredBytes := 0
	tracedHit := false
	tracedTurnHit := false
	tracedPoolHit := false
	hitCount := 0
	missCount := 0
	lastMissIdx := -1
	lastMissBlocks := 0
	lastMissTools := 0
	lastMissText := 0
	lastMissByTurn := "none"
	lastMissXSeq := "none"
	lastMissXTurn := "none"
	var lastMissNamesHash, lastMissArgsHash digest
	for _, cand := range plan.candidates {
		hitKey := cand.prefix
		hitEvent := "cache_hit"
		byTurnReason := "miss"
		v, ok := saved[cand.prefix]
		if ok && !now.Before(v.expires) {
			deleteSavedLocked(cand.prefix)
			if recordMetrics {
				traceLocked(requestID, "cache_expired")
			}
			ok = false
		}
		if !ok {
			if fallbackBlocked {
				byTurnReason = "blocked"
			} else if turnFreq[cand.turnKey] > 1 {
				byTurnReason = "dup"
			} else if slot, hasTurn := byTurn[cand.turnKey]; hasTurn {
				if !now.Before(slot.expires) {
					delete(byTurn, cand.turnKey)
					byTurnReason = "expired"
				} else if slot.ambiguous {
					byTurnReason = "ambig"
				} else if slot.evicted {
					byTurnReason = "evict"
				} else if fv, fok := saved[slot.prefixKey]; fok {
					if !now.Before(fv.expires) {
						deleteSavedLocked(slot.prefixKey)
						if recordMetrics {
							traceLocked(requestID, "cache_expired")
						}
						byTurnReason = "expired"
					} else {
						v = fv
						hitKey = slot.prefixKey
						hitEvent = "cache_hit_turn"
						ok = true
					}
				} else {
					delete(byTurn, cand.turnKey)
					byTurnReason = "dangling"
				}
			}
		}
		if ok && v.targetFormat != "" && v.targetFormat != targetFormatClaude {
			ok = false
			byTurnReason = "fmt"
		}
		var restoredRaw []byte
		xSeqReason := "skip"
		xTurnReason := "skip"
		if ok {
			restoredRaw = v.signed
		} else {
			allowSameExactCross := !fallbackBlocked && turnFreq[cand.turnKey] <= 1 && crossTurnFreq[cand.crossTurnKey] <= 1
			if allowSharedPool || allowSameExactCross {
				if pv, pKey, pEvent, pOK, sr, tr := lookupCrossEntryLocked(plan.callerKey, plan.scope, cand.crossSeqKey, cand.crossTurnKey, cand.hasText, cand.textHash, targetAuthID, targetFormatClaude, targetModel, targetReqModel, allowSharedPool, crossTurnFreq[cand.crossTurnKey] <= 1, !allowSameExactCross, now); pOK {
					if convRaw, convOK := convertSavedEntryForTarget(pv, targetFormatClaude); convOK {
						v = pv
						hitKey = pKey
						hitEvent = pEvent
						restoredRaw = convRaw
						ok = true
					} else {
						xSeqReason = "conv_fail"
						xTurnReason = "conv_fail"
					}
				} else {
					xSeqReason = sr
					xTurnReason = tr
				}
			} else {
				xSeqReason = "dup"
				xTurnReason = "dup"
			}
		}
		if !ok {
			miss = true
			missCount++
			lastMissIdx = cand.msgIdx
			lastMissByTurn = byTurnReason
			lastMissXSeq = xSeqReason
			lastMissXTurn = xTurnReason
			if cand.hasText {
				lastMissText = 1
			} else {
				lastMissText = 0
			}
			lastMissNamesHash = cand.toolNamesHash
			lastMissArgsHash = cand.toolArgsHash
			if m, okM := plan.msgs[cand.msgIdx].(obj); okM {
				if bs, okB := m["content"].([]any); okB {
					lastMissBlocks = len(bs)
					tc := 0
					for _, rb := range bs {
						if bm, okBM := rb.(obj); okBM && bm["type"] == "tool_use" {
							tc++
						}
					}
					lastMissTools = tc
				}
			}
			if allowCrossThoughts {
				m, _ := plan.msgs[cand.msgIdx].(obj)
				next, _ := plan.msgs[cand.msgIdx+1].(obj)
				blocks, _ := m["content"].([]any)
				if next["role"] == "user" && len(blocks) > 0 && !claudeBlocksHaveNonEmptyThinking(blocks) {
					results, _ := next["content"].([]any)
					if complete(blocks, results) {
						thoughts, tBytes := lookupCrossChannelThoughtsLocked(plan.callerKey, cand.crossSeqKey, cand.crossTurnKey, crossTurnFreq[cand.crossTurnKey] <= 1, now)
						if len(thoughts) > 0 && restoredBytes+tBytes <= maxRequestBytes {
							restoredBytes += tBytes
							if crossThoughts == nil {
								crossThoughts = map[int]string{}
							}
							crossThoughts[cand.msgIdx] = strings.Join(thoughts, "\n\n")
						}
					}
				}
			}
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
			if restoredBytes+len(restoredRaw) > maxRequestBytes {
				if recordMetrics {
					traceLocked(requestID, "ineligible_body_size")
				}
				continue
			}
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
			restoredBytes += len(restoredRaw)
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
				// Renew sigOwner via precomputed digests (zero JSON decoding under mu).
				renewTargetFmt := v.targetFormat
				if renewTargetFmt == "" {
					renewTargetFmt = targetFormatClaude
				}
				renewSigOwnerDigestsLocked(v.sigDigests, v.authID, renewTargetFmt, v.model, now.Add(limit.effectiveProvenanceTTL()), now)
			}
			saved[hitKey] = v
			hitCount++
			matched = append(matched, matchedRestore{msgIdx: cand.msgIdx, raw: restoredRaw})
		} else if recordMetrics {
			traceLocked(requestID, "result_mismatch")
		}
	}
	if miss && recordMetrics && diagnostics {
		callerSaved, matchNames, matchArgs := 0, 0, 0
		for _, sv := range saved {
			if sv.callerKey != plan.callerKey {
				continue
			}
			callerSaved++
			if lastMissNamesHash != (digest{}) && sv.capToolNamesHash == lastMissNamesHash {
				matchNames++
			}
			if lastMissArgsHash != (digest{}) && sv.capToolArgsHash == lastMissArgsHash {
				matchArgs++
			}
		}
		log.Printf("relay-signature-compat request=%s diag=claude_miss cands=%d hits=%d misses=%d last_miss_idx=%d last_miss_blocks=%d last_miss_tools=%d last_miss_text=%d by_turn=%s xseq=%s xturn=%s caller_saved=%d match_names=%d match_args=%d pool=%t saved=%d",
			requestDigestHex(requestID), len(plan.candidates), hitCount, missCount, lastMissIdx, lastMissBlocks, lastMissTools, lastMissText, lastMissByTurn, lastMissXSeq, lastMissXTurn, callerSaved, matchNames, matchArgs, allowSharedPool, len(saved))
	}
	return matched, crossThoughts, miss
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
		base := blocks
		hasPlaceholder := false
		for _, raw := range blocks {
			if b, ok := raw.(obj); ok && isPlaceholderClaudeThinkingBlock(b) {
				hasPlaceholder = true
				break
			}
		}
		if hasPlaceholder {
			base = make([]any, 0, len(blocks))
			for _, raw := range blocks {
				if b, ok := raw.(obj); ok && isPlaceholderClaudeThinkingBlock(b) {
					continue
				}
				base = append(base, raw)
			}
		}
		m["content"] = append(signed, base...)
		changed = true
	}
	return changed
}

func replayDirect(requestID string, body obj, a *attempt, callerKey, exactScope, turnScope digest, startPolicyGen uint64) []byte {
	now := time.Now()
	mu.Lock()
	if policyGen != startPolicyGen || a.ruleGen <= authInvalidGen[a.authID] {
		if matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel) {
			curFB := currentCfg.CrossProtocolFallback
			scrubbed, unwrapped := scrubForeignClaudeForTargetLocked(body, a.authID, a.model, a.requestedModel, curFB, now)
			mu.Unlock()
			injected := applyClaudeGeminiFallback(body, a.model, a.requestedModel, curFB, nil)
			recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractClaudeBodySignatureDigests(body), now)
			if scrubbed || unwrapped || injected {
				if unwrapped {
					trace(requestID, "cache_hit_pool")
					trace(requestID, "restored")
				}
				if scrubbed || injected {
					trace(requestID, "cross_protocol_fallback")
				}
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
	fbMode := currentCfg.CrossProtocolFallback
	scrubbedForeign, unwrappedPool := scrubForeignClaudeForTargetLocked(body, a.authID, a.model, a.requestedModel, fbMode, now)
	mu.Unlock()

	var preRestoreRaw []byte
	if scrubbedForeign || unwrappedPool || isGeminiBackedClaudeTarget(a.model, a.requestedModel) {
		preRestoreRaw, _ = json.Marshal(body)
	}

	plan := prepareReplay(body, callerKey, exactScope, turnScope)
	if !plan.valid {
		fallbackInjected := applyClaudeGeminiFallback(body, a.model, a.requestedModel, fbMode, nil)
		recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractClaudeBodySignatureDigests(body), now)
		if scrubbedForeign || unwrappedPool || fallbackInjected {
			if out, err := json.Marshal(body); err == nil && len(out) <= maxRequestBytes {
				if unwrappedPool {
					trace(requestID, "cache_hit_pool")
					trace(requestID, "restored")
				}
				if scrubbedForeign || fallbackInjected {
					trace(requestID, "cross_protocol_fallback")
				}
				return out
			}
		}
		return nil
	}
	now = time.Now()
	mu.Lock()
	if policyGen != startPolicyGen || a.ruleGen <= authInvalidGen[a.authID] {
		curFB := currentCfg.CrossProtocolFallback
		stillMatches := matchesRequestWithAliasesLocked(rules, a.authID, a.model, a.requestedModel)
		if stillMatches {
			sc, uw := scrubForeignClaudeForTargetLocked(body, a.authID, a.model, a.requestedModel, curFB, now)
			if sc {
				scrubbedForeign = true
			}
			if uw {
				unwrappedPool = true
			}
		}
		mu.Unlock()
		fallbackInjected := false
		if stillMatches {
			fallbackInjected = applyClaudeGeminiFallback(body, a.model, a.requestedModel, curFB, nil)
		}
		recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractClaudeBodySignatureDigests(body), now)
		if scrubbedForeign || unwrappedPool || fallbackInjected {
			if unwrappedPool {
				trace(requestID, "cache_hit_pool")
				trace(requestID, "restored")
			}
			if scrubbedForeign || fallbackInjected {
				trace(requestID, "cross_protocol_fallback")
			}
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
	fbMode = currentCfg.CrossProtocolFallback
	allowCross := fbMode != fallbackModeOff && isGeminiBackedClaudeTarget(a.model, a.requestedModel)
	matched, crossThoughts, miss := lookupReplayMatchesLocked(requestID, a.authID, a.model, a.requestedModel, plan, allowCross, now, true)
	if miss {
		if len(saved) == 0 {
			traceLocked(requestID, "cache_miss_empty")
		} else {
			traceLocked(requestID, "cache_miss")
		}
	}
	a.prefix = plan.prefix
	a.crossSeq = plan.crossSeq
	if maxExp := now.Add(limit.Timeout); a.expires.After(maxExp) {
		a.expires = maxExp
	}
	if len(active) < maxActiveAttempts {
		setActiveLocked(requestID, a)
	}
	mu.Unlock()

	didRestore := len(matched) > 0 && applyRestores(plan.msgs, matched)
	didFallback := applyClaudeGeminiFallback(body, a.model, a.requestedModel, fbMode, crossThoughts)
	recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractClaudeBodySignatureDigests(body), now)
	if !didRestore && !scrubbedForeign && !unwrappedPool && !didFallback {
		return nil
	}
	out, err := json.Marshal(body)
	if err != nil || len(out) > maxRequestBytes {
		if len(preRestoreRaw) > 0 {
			var fbBody obj
			if decode(preRestoreRaw, &fbBody) && fbBody != nil {
				fbOnly := applyClaudeGeminiFallback(fbBody, a.model, a.requestedModel, fbMode, nil)
				if scrubbedForeign || unwrappedPool || fbOnly {
					if fbOut, errFB := json.Marshal(fbBody); errFB == nil && len(fbOut) <= maxRequestBytes {
						recordPendingSentSigs(requestID, a.authID, a.targetFormat, a.model, a.requestedModel, extractClaudeBodySignatureDigests(fbBody), now)
						if unwrappedPool {
							trace(requestID, "cache_hit_pool")
							trace(requestID, "restored")
						}
						if scrubbedForeign || fbOnly {
							trace(requestID, "cross_protocol_fallback")
						}
						return fbOut
					}
				}
			}
		}
		return nil
	}
	if unwrappedPool {
		trace(requestID, "cache_hit_pool")
	}
	if didRestore || unwrappedPool {
		trace(requestID, "restored")
	}
	if scrubbedForeign || didFallback {
		trace(requestID, "cross_protocol_fallback")
	}
	return out
}

func sortCanonicalAnys(items []any) {
	if len(items) <= 1 {
		return
	}
	type keyed struct {
		key string
		val any
	}
	ks := make([]keyed, len(items))
	for i, item := range items {
		b, _ := marshalJSONCompact(item)
		ks[i] = keyed{key: string(b), val: item}
	}
	slices.SortStableFunc(ks, func(a, b keyed) int {
		return strings.Compare(a.key, b.key)
	})
	for i, k := range ks {
		items[i] = k.val
	}
}

func sortCanonicalObjs(items []obj) {
	if len(items) <= 1 {
		return
	}
	type keyed struct {
		key string
		val obj
	}
	ks := make([]keyed, len(items))
	for i, item := range items {
		b, _ := marshalJSONCompact(item)
		ks[i] = keyed{key: string(b), val: item}
	}
	slices.SortStableFunc(ks, func(a, b keyed) int {
		return strings.Compare(a.key, b.key)
	})
	for i, k := range ks {
		items[i] = k.val
	}
}

func sanitizeClaudeToolIDCanonical(id string) string {
	var b strings.Builder
	b.Grow(len(id))
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func canonicalJSONValue(v any) any {
	switch x := v.(type) {
	case json.Number:
		s := strings.TrimSpace(x.String())
		if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
			return json.Number(strconv.FormatInt(iv, 10))
		}
		if fv, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(fv) && !math.IsInf(fv, 0) {
			if math.Trunc(fv) == fv && fv >= -9007199254740991 && fv <= 9007199254740991 {
				return json.Number(strconv.FormatInt(int64(fv), 10))
			}
			return json.Number(strconv.FormatFloat(fv, 'g', -1, 64))
		}
		return x
	case obj:
		var out obj
		for k, val := range x {
			nv := canonicalJSONValue(val)
			if out != nil {
				out[k] = nv
				continue
			}
			if !sameCanonicalScalar(val, nv) {
				out = maps.Clone(x)
				out[k] = nv
			}
		}
		if out != nil {
			return out
		}
		return x
	case []any:
		var out []any
		for i, val := range x {
			nv := canonicalJSONValue(val)
			if out != nil {
				out[i] = nv
				continue
			}
			if !sameCanonicalScalar(val, nv) {
				out = slices.Clone(x)
				out[i] = nv
			}
		}
		if out != nil {
			return out
		}
		return x
	default:
		return v
	}
}

func sameCanonicalScalar(a, b any) bool {
	switch av := a.(type) {
	case json.Number:
		bv, ok := b.(json.Number)
		return ok && av == bv
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case nil:
		return b == nil
	default:
		// Maps/slices only compare equal by pointer identity if unchanged; allocate safely.
		return false
	}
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
		if isPlaceholderClaudeThinkingBlock(m) {
			continue
		}
		cur := m
		switch m["type"] {
		case "tool_use":
			// Canonicalize tool_use blocks across upstream SSE extra keys (caller,
			// cache_control, signature, thoughtSignature, index), CPA ID/name
			// sanitization, and JSON number formatting (10.0 vs 10).
			idStr, _ := m["id"].(string)
			nameStr, _ := m["name"].(string)
			var canonIn any = obj{}
			if rawIn, exists := m["input"]; exists && rawIn != nil {
				canonIn = canonicalJSONValue(rawIn)
			}
			cur = obj{
				"type":  "tool_use",
				"id":    sanitizeClaudeToolIDCanonical(idStr),
				"name":  canonicalCrossToolName(nameStr),
				"input": canonIn,
			}
		case "text":
			_, hasCache := m["cache_control"]
			rawCit, hasCit := m["citations"]
			emptyCit := false
			if hasCit {
				if rawCit == nil {
					emptyCit = true
				} else if arr, okArr := rawCit.([]any); okArr && len(arr) == 0 {
					emptyCit = true
				}
			}
			if hasCache || emptyCit {
				c := maps.Clone(m)
				delete(c, "cache_control")
				if emptyCit {
					delete(c, "citations")
				}
				cur = c
			}
		default:
			if _, has := m["cache_control"]; has {
				c := maps.Clone(m)
				delete(c, "cache_control")
				cur = c
			}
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
	hasToolUse := false
	onlyTextAndTool := true
	for _, b := range merged {
		m, ok := b.(obj)
		if !ok {
			onlyTextAndTool = false
			out = append(out, b)
			continue
		}
		if m["type"] == "text" && len(m) == 2 {
			if txt, ok := m["text"].(string); ok && strings.TrimSpace(txt) == "" {
				continue
			}
			out = append(out, m)
			continue
		}
		if m["type"] == "tool_use" {
			hasToolUse = true
			out = append(out, m)
			continue
		}
		onlyTextAndTool = false
		out = append(out, m)
	}
	// OpenAI Chat Completions round-trips consolidate all assistant text ahead of
	// tool_calls and some clients trim leading/trailing whitespace on text content.
	// Canonicalize pure [text*, tool_use+] assistant turns while preserving exact
	// text content so tampered text still fails closed.
	if hasToolUse && onlyTextAndTool {
		var textParts strings.Builder
		toolsOnly := make([]any, 0, len(out))
		for _, b := range out {
			m := b.(obj)
			if m["type"] == "text" {
				if txt, ok := m["text"].(string); ok {
					textParts.WriteString(txt)
				}
				continue
			}
			toolsOnly = append(toolsOnly, m)
		}
		sortCanonicalAnys(toolsOnly)
		trimmed := strings.TrimSpace(textParts.String())
		if trimmed != "" {
			canon := make([]any, 0, 1+len(toolsOnly))
			canon = append(canon, obj{"type": "text", "text": trimmed})
			canon = append(canon, toolsOnly...)
			return canon
		}
		return toolsOnly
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
	crossSeq       digest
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

func maybeRevokePendingOnInBandErrorLocked(id, errText string, now time.Time) {
	if tr, hasTracked := pendingSentSigs[id]; hasTracked && isSignatureRejectionError(400, errText) && len(tr.digests) > 0 {
		delete(pendingSentSigs, id)
		pendingSentTotal.Store(int32(len(pendingSentSigs)))
		revExp := now.Add(limit.effectiveProvenanceTTL())
		if revokeSigDigestsLocked(tr.digests, tr.authID, tr.targetFormat, tr.model, tr.requestedModel, revExp, now) > 0 {
			traceLocked(id, "signature_revoked")
		}
	}
	traceLocked(id, "upstream_error")
}

func completeRequestWithStatus(id string, statusCode int, errText string) {
	var res consumeResult
	now := time.Now()
	mu.Lock()
	if tr, hasTracked := pendingSentSigs[id]; hasTracked {
		delete(pendingSentSigs, id)
		pendingSentTotal.Store(int32(len(pendingSentSigs)))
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
				crossSeq:       a.crossSeq,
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
		finalizeGeminiCapture(id, res.authID, res.model, res.requestedModel, res.callerKey, res.scope, res.prefix, res.historyHash, res.crossSeq, res.blocks, res.finishReason, res.hasPartialArgs, rawNonStream, stream, res.curGen, res.startRuleGen, res.ttl)
		return
	}
	finalizeCaptureWithAlias(id, res.authID, res.model, res.requestedModel, res.callerKey, res.scope, res.prefix, res.crossSeq, res.blocks, rawNonStream, stream, res.curGen, res.startRuleGen, res.ttl)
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
				sawErr := a.geminiSSE.sawError
				errText := a.geminiSSE.errPayload
				deleteActiveLocked(id)
				if sawErr {
					maybeRevokePendingOnInBandErrorLocked(id, errText, time.Now())
				} else {
					traceLocked(id, "no_signed_tool")
				}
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
				sawErr := a.sse.sawError
				errText := a.sse.errPayload
				deleteActiveLocked(id)
				if sawErr {
					maybeRevokePendingOnInBandErrorLocked(id, errText, time.Now())
				} else {
					traceLocked(id, "no_signed_tool")
				}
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
		crossSeq:       a.crossSeq,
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
	finalizeCaptureWithAlias(id, authID, model, "", callerKey, scope, prefix, digest{}, blocks, rawNonStream, stream, startCacheGen, startRuleGen, ttl)
}

func finalizeCaptureWithAlias(id, authID, model, requestedModel string, callerKey, scope, prefix, prevCrossSeq digest, blocks []any, rawNonStream []byte, stream bool, startCacheGen, startRuleGen uint64, ttl time.Duration) {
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
	var crossSeqKey, crossTurnKey digest
	meta := entryMeta{scope: scope}
	if ct := canonicalCrossToolItemsFromClaude(visible); ct.ok {
		crossSeqKey, crossTurnKey = computeCrossTurnKeys(callerKey, prevCrossSeq, ct.items)
		meta.capTools = ct.toolCount
		meta.capHasText = ct.hasText
		meta.capTextHash = ct.textHash
		meta.capToolNamesHash = ct.toolNamesHash
		meta.capToolArgsHash = ct.toolArgsHash
	}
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
	storeSavedEntryLocked(id, authID, model, requestedModel, targetFormatClaude, callerKey, key, turnKey, crossSeqKey, crossTurnKey, meta, raw, savedDigests, exp, now)
}

func refreshCrossSlotExpiryLocked(m map[digest]turnSlot, crossKey, hitKey digest, newExp time.Time) {
	if crossKey == (digest{}) {
		return
	}
	if slot, ok := m[crossKey]; ok {
		if (!slot.ambiguous && !slot.evicted && slot.prefixKey == hitKey) || slot.ambiguous {
			if newExp.After(slot.expires) {
				slot.expires = newExp
				m[crossKey] = slot
			}
		}
	}
}

func registerCrossSlotLocked(m map[digest]turnSlot, crossKey, entryKey, callerKey digest, nextThoughts []string, nextDigests []digest, exp time.Time) {
	if crossKey == (digest{}) {
		return
	}
	if existing, has := m[crossKey]; has {
		later := exp
		if existing.expires.After(later) {
			later = existing.expires
		}
		if existing.ambiguous || existing.evicted {
			m[crossKey] = turnSlot{callerKey: callerKey, ambiguous: true, expires: later}
			return
		}
		if existing.prefixKey != entryKey {
			if prev, ok := saved[existing.prefixKey]; ok {
				if !slices.Equal(extractThoughtsFromRaw(prev.targetFormat, prev.signed), nextThoughts) ||
					!slices.Equal(prev.sigDigests, nextDigests) {
					m[crossKey] = turnSlot{callerKey: callerKey, ambiguous: true, expires: later}
					return
				}
			}
		}
		m[crossKey] = turnSlot{callerKey: callerKey, prefixKey: entryKey, expires: later}
		return
	}
	setCrossSlotLocked(m, crossKey, turnSlot{callerKey: callerKey, prefixKey: entryKey, expires: exp})
}

func entryHasRevokedDigestLocked(digests []digest, targetAuthID, targetFormat, targetModel, targetReqModel string, now time.Time) bool {
	for _, k := range digests {
		rrec, hasRev := revokedSig[k]
		if !hasRev {
			continue
		}
		rrec.owners = pruneExpiredOwners(rrec.owners, now)
		if len(rrec.owners) == 0 {
			delete(revokedSig, k)
			continue
		}
		revokedSig[k] = rrec
		for i := range rrec.owners {
			o := rrec.owners[i]
			if (o.targetFormat == targetFormat && o.authID == targetAuthID && o.model == targetModel) ||
				sameSharedPoolLocked(targetAuthID, targetModel, targetReqModel, o.authID, o.model, o.requestedModel) {
				return true
			}
		}
	}
	return false
}

func lookupCrossEntryFromMapLocked(m map[digest]turnSlot, crossKey, callerKey, planScope digest, candHasText bool, candTextHash digest, targetAuthID, targetFormat, targetModel, targetReqModel string, allowSharedPool, fallbackBlocked bool, now time.Time) (entry, digest, string, bool, string) {
	if crossKey == (digest{}) {
		return entry{}, digest{}, "", false, "empty"
	}
	slot, ok := m[crossKey]
	if !ok {
		return entry{}, digest{}, "", false, "miss"
	}
	if !now.Before(slot.expires) {
		delete(m, crossKey)
		return entry{}, digest{}, "", false, "expired"
	}
	if slot.ambiguous {
		return entry{}, digest{}, "", false, "ambig"
	}
	if slot.evicted {
		return entry{}, digest{}, "", false, "evict"
	}
	v, ok := saved[slot.prefixKey]
	if !ok {
		delete(m, crossKey)
		return entry{}, digest{}, "", false, "dangling"
	}
	if !now.Before(v.expires) {
		deleteSavedLocked(slot.prefixKey)
		return entry{}, digest{}, "", false, "expired"
	}
	if v.callerKey != callerKey {
		return entry{}, digest{}, "", false, "caller"
	}
	if !matchesRequestWithAliasesLocked(rules, v.authID, v.model, v.requestedModel) {
		return entry{}, digest{}, "", false, "rule"
	}
	// Preserve tamper resistance: if both captured turn and replayed candidate carry
	// visible text, require exact match; only allow omitted commentary text (candHasText == false).
	if candHasText && v.capHasText && candTextHash != v.capTextHash {
		return entry{}, digest{}, "", false, "text_diff"
	}
	srcFmt := v.targetFormat
	if srcFmt == "" {
		srcFmt = targetFormatClaude
	}
	sameExact := v.authID == targetAuthID && srcFmt == targetFormat && v.model == targetModel
	hitEvent := ""
	if sameExact && v.scope == planScope && !fallbackBlocked {
		hitEvent = "cache_hit_turn"
	} else if allowSharedPool && sameSharedPoolLocked(targetAuthID, targetModel, targetReqModel, v.authID, v.model, v.requestedModel) {
		hitEvent = "cache_hit_pool"
	} else if !allowSharedPool {
		if sameExact {
			return entry{}, digest{}, "", false, "scope"
		}
		return entry{}, digest{}, "", false, "pool_off"
	} else {
		return entry{}, digest{}, "", false, "pool_no"
	}
	if entryHasRevokedDigestLocked(v.sigDigests, targetAuthID, targetFormat, targetModel, targetReqModel, now) {
		return entry{}, digest{}, "", false, "revoked"
	}
	return v, slot.prefixKey, hitEvent, true, "hit"
}

func lookupCrossEntryLocked(callerKey, planScope, crossSeqKey, crossTurnKey digest, candHasText bool, candTextHash digest, targetAuthID, targetFormat, targetModel, targetReqModel string, allowSharedPool, allowByTurn, fallbackBlocked bool, now time.Time) (entry, digest, string, bool, string, string) {
	v, key, ev, ok, seqReason := lookupCrossEntryFromMapLocked(byCrossSeq, crossSeqKey, callerKey, planScope, candHasText, candTextHash, targetAuthID, targetFormat, targetModel, targetReqModel, allowSharedPool, fallbackBlocked, now)
	if ok {
		return v, key, ev, true, seqReason, "skip"
	}
	if !allowByTurn {
		return entry{}, digest{}, "", false, seqReason, "dup"
	}
	v, key, ev, ok, turnReason := lookupCrossEntryFromMapLocked(byCrossTurn, crossTurnKey, callerKey, planScope, candHasText, candTextHash, targetAuthID, targetFormat, targetModel, targetReqModel, allowSharedPool, fallbackBlocked, now)
	if ok {
		return v, key, ev, true, seqReason, turnReason
	}
	return entry{}, digest{}, "", false, seqReason, turnReason
}

// convertSavedEntryForTarget losslessly adapts a shared-pool cached signature entry
// between Gemini and Anthropic-protocol Gemini relay representations, preserving
// both the real cryptographic thought signature and original thinking text.
func convertSavedEntryForTarget(v entry, targetFormat string) ([]byte, bool) {
	if len(v.signed) == 0 {
		return nil, false
	}
	srcFmt := v.targetFormat
	if srcFmt == "" {
		srcFmt = targetFormatClaude
	}
	if srcFmt == targetFormat {
		return v.signed, true
	}
	if srcFmt == targetFormatGemini && targetFormat == targetFormatClaude {
		var st geminiSavedTurn
		if !decode(v.signed, &st) || !st.validForReplay() {
			return nil, false
		}
		realSig := strings.TrimSpace(st.FirstFuncSig)
		if !isAdmissibleGeminiReplaySig(realSig) {
			realSig = ""
			for i := len(st.LeadingThoughts) - 1; i >= 0; i-- {
				if sig, ok := geminiPartSig(st.LeadingThoughts[i]); ok && isAdmissibleGeminiReplaySig(sig) {
					realSig = sig
					break
				}
			}
		}
		realSig = normalizeSigPayload(realSig)
		if realSig == "" {
			return nil, false
		}
		var thoughtParts []string
		for _, t := range st.LeadingThoughts {
			if txt, ok := t["text"].(string); ok && strings.TrimSpace(txt) != "" {
				thoughtParts = append(thoughtParts, txt)
			}
		}
		thoughtText := strings.Join(thoughtParts, "\n\n")
		if strings.TrimSpace(thoughtText) == "" {
			thoughtText = claudeGeminiBypassThinkingText
		}
		out, err := json.Marshal([]any{obj{
			"type":      "thinking",
			"thinking":  thoughtText,
			"signature": realSig,
		}})
		if err != nil {
			return nil, false
		}
		return out, true
	}
	if srcFmt == targetFormatClaude && targetFormat == targetFormatGemini {
		var blocks []any
		if !decode(v.signed, &blocks) || len(blocks) == 0 {
			return nil, false
		}
		var leadingThoughts []obj
		realSig := ""
		for _, rawB := range blocks {
			b, ok := rawB.(obj)
			if !ok || b["type"] != "thinking" {
				continue
			}
			if sig, _ := b["signature"].(string); isAdmissibleGeminiReplaySig(sig) {
				realSig = strings.TrimSpace(sig)
			}
			if txt, _ := b["thinking"].(string); strings.TrimSpace(txt) != "" {
				leadingThoughts = append(leadingThoughts, obj{
					"thought": true,
					"text":    txt,
				})
			}
		}
		realSig = normalizeSigPayload(realSig)
		if !isAdmissibleGeminiReplaySig(realSig) {
			return nil, false
		}
		st := geminiSavedTurn{
			LeadingThoughts: leadingThoughts,
			FirstFuncSig:    realSig,
			HasFunctionCall: true,
		}
		if !st.validForReplay() {
			return nil, false
		}
		out, err := json.Marshal(st)
		if err != nil {
			return nil, false
		}
		return out, true
	}
	return nil, false
}

func lookupCrossChannelThoughtsFromMapLocked(m map[digest]turnSlot, crossKey, callerKey digest, now time.Time) ([]string, int, bool) {
	if crossKey == (digest{}) {
		return nil, 0, false
	}
	slot, ok := m[crossKey]
	if !ok {
		return nil, 0, false
	}
	if !now.Before(slot.expires) {
		delete(m, crossKey)
		return nil, 0, false
	}
	if slot.ambiguous || slot.evicted {
		return nil, 0, false
	}
	v, ok := saved[slot.prefixKey]
	if !ok {
		delete(m, crossKey)
		return nil, 0, false
	}
	if !now.Before(v.expires) {
		deleteSavedLocked(slot.prefixKey)
		return nil, 0, false
	}
	if v.callerKey != callerKey || !matchesRequestWithAliasesLocked(rules, v.authID, v.model, v.requestedModel) {
		return nil, 0, false
	}
	thoughts := extractThoughtsFromRaw(v.targetFormat, v.signed)
	if len(thoughts) == 0 {
		return nil, 0, true
	}
	lruSeq++
	v.seq = lruSeq
	if limit.TTL > 0 {
		newExp := now.Add(limit.TTL)
		if newExp.After(v.expires) {
			v.expires = newExp
		}
		refreshCrossSlotExpiryLocked(byCrossSeq, v.crossSeqKey, slot.prefixKey, newExp)
		refreshCrossSlotExpiryLocked(byCrossTurn, v.crossTurnKey, slot.prefixKey, newExp)
	}
	saved[slot.prefixKey] = v
	totalBytes := 0
	for _, t := range thoughts {
		totalBytes += len(t)
	}
	return thoughts, totalBytes, true
}

func lookupCrossChannelThoughtsLocked(callerKey, crossSeqKey, crossTurnKey digest, allowByTurn bool, now time.Time) ([]string, int) {
	if thoughts, nBytes, matched := lookupCrossChannelThoughtsFromMapLocked(byCrossSeq, crossSeqKey, callerKey, now); matched {
		return thoughts, nBytes
	}
	if allowByTurn {
		if thoughts, nBytes, matched := lookupCrossChannelThoughtsFromMapLocked(byCrossTurn, crossTurnKey, callerKey, now); matched {
			return thoughts, nBytes
		}
	}
	return nil, 0
}

func storeSavedEntryLocked(id, authID, model, requestedModel, targetFormat string, callerKey, key, turnKey, crossSeqKey, crossTurnKey digest, meta entryMeta, raw []byte, digests []digest, exp, now time.Time) {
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
		expires:          exp,
		signed:           raw,
		sigDigests:       digests,
		authID:           authID,
		model:            model,
		requestedModel:   requestedModel,
		targetFormat:     targetFormat,
		callerKey:        callerKey,
		scope:            meta.scope,
		turnKey:          turnKey,
		crossSeqKey:      crossSeqKey,
		crossTurnKey:     crossTurnKey,
		capTools:         meta.capTools,
		capHasText:       meta.capHasText,
		capTextHash:      meta.capTextHash,
		capToolNamesHash: meta.capToolNamesHash,
		capToolArgsHash:  meta.capToolArgsHash,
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
	if crossSeqKey != (digest{}) || crossTurnKey != (digest{}) {
		nextThoughts := extractThoughtsFromRaw(targetFormat, raw)
		registerCrossSlotLocked(byCrossSeq, crossSeqKey, key, callerKey, nextThoughts, digests, exp)
		registerCrossSlotLocked(byCrossTurn, crossTurnKey, key, callerKey, nextThoughts, digests, exp)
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
	sawError      bool
	errPayload    string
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
		Error json.RawMessage `json:"error"`
	}
	if !decode(line[5:], &e) {
		return false, true, false
	}
	if e.Type == "error" || (e.Type == "" && len(bytes.TrimSpace(e.Error)) > 0 && !bytes.Equal(bytes.TrimSpace(e.Error), []byte("null"))) {
		p.sawError = true
		rawErr := bytes.TrimSpace(line[5:])
		if len(rawErr) <= 4096 {
			p.errPayload = string(rawErr)
		} else {
			p.errPayload = string(rawErr[:4096])
		}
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
				if len(args) > 0 {
					p.block["input"] = args
				} else if origIn, okOrig := p.block["input"].(obj); !okOrig || len(origIn) == 0 {
					p.block["input"] = args
				}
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
