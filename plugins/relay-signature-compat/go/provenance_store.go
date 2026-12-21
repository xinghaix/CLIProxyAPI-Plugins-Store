package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	provenanceSnapshotSchemaVersion = 1
	maxProvenanceSnapshotBytes      = 16 << 20
	defaultProvenanceDirName        = "relay-signature-compat"
	defaultProvenanceFileName       = "provenance-v1.json"
	provenanceEnvFileKey            = "RELAY_SIGNATURE_COMPAT_PROVENANCE_FILE"
)

type persistedOwnerScope struct {
	AuthID         string `json:"a"`
	TargetFormat   string `json:"f"`
	Model          string `json:"m"`
	RequestedModel string `json:"rm,omitempty"`
	ExpiresUnix    int64  `json:"e"`
}

type persistedSigOwnerEntry struct {
	DigestHex string                `json:"d"`
	Seq       uint64                `json:"seq"`
	Owners    []persistedOwnerScope `json:"owners"`
}

type provenanceSnapshot struct {
	SchemaVersion int                      `json:"schema_version"`
	SavedAt       string                   `json:"saved_at"`
	Entries       []persistedSigOwnerEntry `json:"entries"`
	Revoked       []persistedSigOwnerEntry `json:"revoked,omitempty"`
}

// Lock ordering invariant: provIOMu may acquire mu briefly for snapshotting or
// merging, but mu MUST NEVER acquire provIOMu or perform any disk I/O.
var (
	provIOMu          sync.Mutex
	provFlushWg       sync.WaitGroup
	provFlushInFlight atomic.Bool

	// Under mu:
	provEnabled          bool
	provPath             string
	provDirty            bool
	provDirtySeq         uint64
	provStopping         bool
	provFlushTimer       *time.Timer
	provLastFlushAttempt time.Time
	provLastFlushedAt    time.Time
	provLastLoadedAt     time.Time
	provLoadedCount      int
	provFileBytes        int64
	provLastError        string

	// Test seam: defaults to resolveDefaultProvenancePath in production.
	// Unit tests override this so unrelated tests do not touch host cache dirs.
	defaultProvenancePathFn = resolveDefaultProvenancePath
)

func resolveDefaultProvenancePath() (string, error) {
	if envPath := strings.TrimSpace(os.Getenv(provenanceEnvFileKey)); envPath != "" {
		return filepath.Abs(filepath.Clean(envPath))
	}
	if cacheDir, err := os.UserCacheDir(); err == nil && strings.TrimSpace(cacheDir) != "" {
		return filepath.Abs(filepath.Join(cacheDir, defaultProvenanceDirName, defaultProvenanceFileName))
	}
	return filepath.Abs(filepath.Join("data", defaultProvenanceDirName, defaultProvenanceFileName))
}

func resolveProvenanceStorage(cfg config) (enabled bool, resolvedPath string, err error) {
	mode := cfg.ProvenancePersistence
	if mode == "" {
		mode = persistenceModeAuto
	}
	if mode == persistenceModeOff {
		return false, "", nil
	}
	if strings.TrimSpace(cfg.ProvenanceFile) != "" {
		abs, errAbs := filepath.Abs(filepath.Clean(cfg.ProvenanceFile))
		if errAbs != nil {
			return false, "", fmt.Errorf("resolve provenance-file: %w", errAbs)
		}
		return true, abs, nil
	}
	if defaultProvenancePathFn == nil {
		return false, "", nil
	}
	p, errDef := defaultProvenancePathFn()
	if errDef != nil {
		return false, "", errDef
	}
	if strings.TrimSpace(p) == "" {
		return false, "", nil
	}
	return true, p, nil
}

func stopProvenanceTimerLocked() {
	if provFlushTimer != nil {
		provFlushTimer.Stop()
		provFlushTimer = nil
	}
}

func resetProvenanceRuntimeLocked(enabled bool, path string) {
	stopProvenanceTimerLocked()
	provEnabled = enabled
	provPath = path
	provDirty = false
	provDirtySeq = 0
	provLastFlushAttempt = time.Time{}
	provLastFlushedAt = time.Time{}
	provLastLoadedAt = time.Time{}
	provLoadedCount = 0
	provFileBytes = 0
	provLastError = ""
}

func sanitizeStoreError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 160 {
		msg = msg[:160]
	}
	return msg
}

func markSigOwnerDirtyLocked(now time.Time) {
	provDirty = true
	provDirtySeq++
	maybeScheduleProvenanceFlushLocked(now)
}

func maybeScheduleProvenanceFlushLocked(now time.Time) {
	if !provEnabled || provPath == "" || !provDirty || provStopping {
		return
	}
	interval := limit.ProvenanceFlushInterval
	if interval <= 0 {
		interval = defaultProvenanceFlushInterval
	}
	if !provLastFlushAttempt.IsZero() {
		elapsed := now.Sub(provLastFlushAttempt)
		if elapsed < interval {
			// Arm a single trailing debounce timer so idle dirty writes flush
			// automatically once the throttle window elapses (resilient to SIGKILL).
			if provFlushTimer == nil {
				wait := interval - elapsed
				if wait < time.Millisecond {
					wait = time.Millisecond
				}
				provFlushTimer = time.AfterFunc(wait, onProvenanceFlushTimer)
			}
			return
		}
	}
	if !provFlushInFlight.CompareAndSwap(false, true) {
		return
	}
	stopProvenanceTimerLocked()
	provLastFlushAttempt = now
	provFlushWg.Add(1)
	go func() {
		defer provFlushWg.Done()
		defer provFlushInFlight.Store(false)
		_, _, _, _ = flushProvenanceSnapshot("auto")
		// If new writes arrived while flushing, arm the trailing timer.
		mu.Lock()
		if provDirty && provEnabled && provPath != "" && !provStopping {
			maybeScheduleProvenanceFlushLocked(time.Now())
		}
		mu.Unlock()
	}()
}

func onProvenanceFlushTimer() {
	mu.Lock()
	provFlushTimer = nil
	if provDirty && provEnabled && provPath != "" && !provStopping {
		maybeScheduleProvenanceFlushLocked(time.Now())
	}
	mu.Unlock()
}

func verifyPathNoSymlink(targetPath string) error {
	clean := filepath.Clean(targetPath)
	dir := filepath.Dir(clean)
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("provenance directory must not be a symlink")
		}
		if !info.IsDir() {
			return fmt.Errorf("provenance parent path is not a directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect provenance directory: %w", err)
	}
	if info, err := os.Lstat(clean); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("provenance file must not be a symlink")
		}
		if info.IsDir() {
			return fmt.Errorf("provenance file path is a directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect provenance file: %w", err)
	}
	return nil
}

func decodePersistedOwnerMap(rawEntries []persistedSigOwnerEntry, targetRules ruleSet, maxEntries int, maxExp, now time.Time) (map[digest]sigOwnerRecord, uint64) {
	type candidate struct {
		key digest
		rec sigOwnerRecord
	}
	cands := make([]candidate, 0, min(len(rawEntries), maxEntries))
	var maxSeq uint64
	for _, e := range rawEntries {
		if len(e.DigestHex) != 64 {
			continue
		}
		rawDigest, errHex := hex.DecodeString(e.DigestHex)
		if errHex != nil || len(rawDigest) != 32 {
			continue
		}
		var k digest
		copy(k[:], rawDigest)
		owners := make([]sigOwnerScope, 0, min(len(e.Owners), maxOwnersPerSig))
		for _, o := range e.Owners {
			if o.AuthID == "" || strings.TrimSpace(o.Model) == "" || !isSupportedTargetFormat(o.TargetFormat) {
				continue
			}
			exp := time.Unix(o.ExpiresUnix, 0)
			if !now.Before(exp) {
				continue
			}
			if !maxExp.IsZero() && exp.After(maxExp) {
				exp = maxExp
			}
			if targetRules != nil && !targetRules.matchesRequest(o.AuthID, o.Model, o.RequestedModel) {
				continue
			}
			dup := false
			for i := range owners {
				if owners[i].authID == o.AuthID && owners[i].targetFormat == o.TargetFormat && owners[i].model == o.Model {
					if exp.After(owners[i].expires) {
						owners[i].expires = exp
					}
					if owners[i].requestedModel == "" && o.RequestedModel != "" {
						owners[i].requestedModel = o.RequestedModel
					}
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			scope := sigOwnerScope{
				authID:         o.AuthID,
				targetFormat:   o.TargetFormat,
				model:          o.Model,
				requestedModel: o.RequestedModel,
				expires:        exp,
			}
			if len(owners) >= maxOwnersPerSig {
				victim := 0
				for i := 1; i < len(owners); i++ {
					if owners[i].expires.Before(owners[victim].expires) {
						victim = i
					}
				}
				if exp.After(owners[victim].expires) {
					owners[victim] = scope
				}
			} else {
				owners = append(owners, scope)
			}
		}
		if len(owners) == 0 {
			continue
		}
		if e.Seq > maxSeq {
			maxSeq = e.Seq
		}
		cands = append(cands, candidate{
			key: k,
			rec: sigOwnerRecord{owners: owners, seq: e.Seq},
		})
	}
	if len(cands) > maxEntries {
		sort.Slice(cands, func(i, j int) bool {
			return cands[i].rec.seq > cands[j].rec.seq
		})
		cands = cands[:maxEntries]
	}
	out := make(map[digest]sigOwnerRecord, len(cands))
	for _, c := range cands {
		out[c.key] = c.rec
	}
	return out, maxSeq
}

func loadProvenanceSnapshot(path string, targetRules ruleSet, maxExp time.Time, now time.Time) (owners map[digest]sigOwnerRecord, revoked map[digest]sigOwnerRecord, maxSeq uint64, fileBytes int64, err error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil, 0, 0, nil
	}
	if err := verifyPathNoSymlink(path); err != nil {
		return nil, nil, 0, 0, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, 0, 0, nil
		}
		return nil, nil, 0, 0, fmt.Errorf("stat provenance snapshot: %w", err)
	}
	if info.Size() > maxProvenanceSnapshotBytes {
		return nil, nil, 0, info.Size(), fmt.Errorf("provenance snapshot exceeds %d bytes", maxProvenanceSnapshotBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, 0, 0, nil
		}
		return nil, nil, 0, 0, fmt.Errorf("read provenance snapshot: %w", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil, 0, int64(len(raw)), nil
	}
	var snap provenanceSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, nil, 0, int64(len(raw)), fmt.Errorf("decode provenance snapshot: %w", err)
	}
	if snap.SchemaVersion != provenanceSnapshotSchemaVersion {
		return nil, nil, 0, int64(len(raw)), fmt.Errorf("unsupported provenance snapshot schema_version=%d", snap.SchemaVersion)
	}
	owners, seq1 := decodePersistedOwnerMap(snap.Entries, targetRules, maxSigOwnerEntries, maxExp, now)
	revoked, seq2 := decodePersistedOwnerMap(snap.Revoked, targetRules, maxRevokedSigEntries, maxExp, now)
	maxSeq = max(seq1, seq2)
	return owners, revoked, maxSeq, int64(len(raw)), nil
}

func mergeOwnerMapLocked(dst *map[digest]sigOwnerRecord, loaded map[digest]sigOwnerRecord, maxEntries int, evictFn func(time.Time), maxSeq uint64, now time.Time) int {
	if len(loaded) == 0 {
		return 0
	}
	if *dst == nil {
		*dst = map[digest]sigOwnerRecord{}
	}
	if maxSeq > lruSeq {
		lruSeq = maxSeq
	}
	mergedCount := 0
	for k, incoming := range loaded {
		for _, incOwner := range incoming.owners {
			if now.Before(incOwner.expires) && incOwner.requestedModel != "" {
				recordObservedAliasLocked(incOwner.authID, incOwner.model, incOwner.requestedModel)
			}
		}
		existing, exists := (*dst)[k]
		if !exists {
			if len(*dst) >= maxEntries {
				evictFn(now)
			}
			if incoming.seq == 0 {
				lruSeq++
				incoming.seq = lruSeq
			}
			(*dst)[k] = incoming
			mergedCount++
			continue
		}
		existing.owners = pruneExpiredOwners(existing.owners, now)
		changed := false
		for _, incOwner := range incoming.owners {
			if !now.Before(incOwner.expires) {
				continue
			}
			found := false
			for i := range existing.owners {
				if existing.owners[i].authID == incOwner.authID &&
					existing.owners[i].targetFormat == incOwner.targetFormat &&
					existing.owners[i].model == incOwner.model {
					if incOwner.expires.After(existing.owners[i].expires) {
						existing.owners[i].expires = incOwner.expires
						changed = true
					}
					if existing.owners[i].requestedModel == "" && incOwner.requestedModel != "" {
						existing.owners[i].requestedModel = incOwner.requestedModel
					}
					found = true
					break
				}
			}
			if !found {
				if len(existing.owners) >= maxOwnersPerSig {
					victim := 0
					for i := 1; i < len(existing.owners); i++ {
						if existing.owners[i].expires.Before(existing.owners[victim].expires) {
							victim = i
						}
					}
					if incOwner.expires.After(existing.owners[victim].expires) {
						existing.owners[victim] = incOwner
						changed = true
					}
				} else {
					existing.owners = append(existing.owners, incOwner)
					changed = true
				}
			}
		}
		if incoming.seq > existing.seq {
			existing.seq = incoming.seq
		}
		if len(existing.owners) > 0 {
			(*dst)[k] = existing
		}
		if changed {
			mergedCount++
		}
	}
	return mergedCount
}

func loadAndMergeProvenanceFromDisk(path string, expectedConfigGen uint64, targetRules ruleSet, maxExp time.Time) {
	if strings.TrimSpace(path) == "" {
		return
	}
	provIOMu.Lock()
	defer provIOMu.Unlock()

	now := time.Now()
	entries, revoked, maxSeq, fileBytes, err := loadProvenanceSnapshot(path, targetRules, maxExp, now)

	mu.Lock()
	defer mu.Unlock()
	if expectedConfigGen != 0 && configGen != expectedConfigGen {
		return
	}
	if !provEnabled || provPath != path {
		return
	}
	if err != nil {
		provLastError = sanitizeStoreError(err)
		traceLocked("", "provenance_load_error")
		return
	}
	provLastError = ""
	provFileBytes = fileBytes
	mergedOwners := mergeOwnerMapLocked(&sigOwner, entries, maxSigOwnerEntries, evictOldestSigOwnerLocked, maxSeq, now)
	mergedRevoked := mergeOwnerMapLocked(&revokedSig, revoked, maxRevokedSigEntries, evictOldestRevokedSigLocked, maxSeq, now)
	if mergedOwners+mergedRevoked > 0 {
		provLoadedCount = mergedOwners
		provLastLoadedAt = now.UTC()
		traceLocked("", "provenance_loaded")
	}
}

func atomicWriteProvenanceFile(targetPath string, data []byte) error {
	if err := verifyPathNoSymlink(targetPath); err != nil {
		return err
	}
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create provenance dir: %w", err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(dir, 0o700)
	}
	tmp, err := os.CreateTemp(dir, ".provenance-*.tmp")
	if err != nil {
		return fmt.Errorf("create provenance temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("chmod provenance temp file: %w", err)
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write provenance temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync provenance temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close provenance temp file: %w", err)
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		if runtime.GOOS == "windows" {
			_ = os.Remove(targetPath)
			if errRetry := os.Rename(tmpName, targetPath); errRetry != nil {
				return fmt.Errorf("replace provenance file: %w", errRetry)
			}
		} else {
			return fmt.Errorf("replace provenance file: %w", err)
		}
	}
	cleanup = false
	if runtime.GOOS != "windows" {
		_ = os.Chmod(targetPath, 0o600)
	}
	return nil
}

func snapshotOwnerMapLocked(src map[digest]sigOwnerRecord, now time.Time) []persistedSigOwnerEntry {
	out := make([]persistedSigOwnerEntry, 0, len(src))
	for k, rec := range src {
		owners := make([]persistedOwnerScope, 0, len(rec.owners))
		for _, o := range rec.owners {
			if !now.Before(o.expires) {
				continue
			}
			owners = append(owners, persistedOwnerScope{
				AuthID:         o.authID,
				TargetFormat:   o.targetFormat,
				Model:          o.model,
				RequestedModel: o.requestedModel,
				ExpiresUnix:    o.expires.Unix(),
			})
		}
		if len(owners) == 0 {
			continue
		}
		out = append(out, persistedSigOwnerEntry{
			DigestHex: hex.EncodeToString(k[:]),
			Seq:       rec.seq,
			Owners:    owners,
		})
	}
	return out
}

func flushProvenanceSnapshot(reason string) (flushed bool, entryCount int, writtenBytes int64, err error) {
	provIOMu.Lock()
	defer provIOMu.Unlock()

	now := time.Now()
	mu.Lock()
	enabled := provEnabled
	path := provPath
	dirty := provDirty
	snapDirtySeq := provDirtySeq
	force := reason == "manual" || reason == "clear"
	if !enabled || path == "" || (!force && !dirty) {
		mu.Unlock()
		return false, 0, 0, nil
	}
	entries := snapshotOwnerMapLocked(sigOwner, now)
	revoked := snapshotOwnerMapLocked(revokedSig, now)
	mu.Unlock()

	sortEntries := func(items []persistedSigOwnerEntry) {
		sort.Slice(items, func(i, j int) bool {
			if items[i].Seq != items[j].Seq {
				return items[i].Seq < items[j].Seq
			}
			return items[i].DigestHex < items[j].DigestHex
		})
	}
	sortEntries(entries)
	sortEntries(revoked)
	snap := provenanceSnapshot{
		SchemaVersion: provenanceSnapshotSchemaVersion,
		SavedAt:       now.UTC().Format(time.RFC3339),
		Entries:       entries,
		Revoked:       revoked,
	}
	data, errMarshal := json.Marshal(snap)
	if errMarshal != nil {
		mu.Lock()
		provLastError = sanitizeStoreError(errMarshal)
		traceLocked("", "provenance_flush_error")
		mu.Unlock()
		return false, 0, 0, errMarshal
	}
	if errWrite := atomicWriteProvenanceFile(path, data); errWrite != nil {
		mu.Lock()
		if provPath == path {
			provLastError = sanitizeStoreError(errWrite)
			traceLocked("", "provenance_flush_error")
		}
		mu.Unlock()
		return false, 0, 0, errWrite
	}

	mu.Lock()
	if provPath == path {
		provLastFlushedAt = now.UTC()
		provFileBytes = int64(len(data))
		provLastError = ""
		if provDirtySeq == snapDirtySeq {
			provDirty = false
		}
		traceLocked("", "provenance_flushed")
	}
	mu.Unlock()
	return true, len(entries), int64(len(data)), nil
}
