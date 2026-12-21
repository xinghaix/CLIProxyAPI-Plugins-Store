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
	AuthID       string `json:"a"`
	TargetFormat string `json:"f"`
	Model        string `json:"m"`
	ExpiresUnix  int64  `json:"e"`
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

func resetProvenanceRuntimeLocked(enabled bool, path string) {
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
	if !provLastFlushAttempt.IsZero() && now.Sub(provLastFlushAttempt) < interval {
		return
	}
	if !provFlushInFlight.CompareAndSwap(false, true) {
		return
	}
	provLastFlushAttempt = now
	provFlushWg.Add(1)
	go func() {
		defer provFlushWg.Done()
		defer provFlushInFlight.Store(false)
		_, _, _, _ = flushProvenanceSnapshot("auto")
	}()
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

func loadProvenanceSnapshot(path string, targetRules ruleSet, maxExp time.Time, now time.Time) (map[digest]sigOwnerRecord, uint64, int64, int, error) {
	if strings.TrimSpace(path) == "" {
		return nil, 0, 0, 0, nil
	}
	if err := verifyPathNoSymlink(path); err != nil {
		return nil, 0, 0, 0, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, 0, 0, nil
		}
		return nil, 0, 0, 0, fmt.Errorf("stat provenance snapshot: %w", err)
	}
	if info.Size() > maxProvenanceSnapshotBytes {
		return nil, 0, info.Size(), 0, fmt.Errorf("provenance snapshot exceeds %d bytes", maxProvenanceSnapshotBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, 0, 0, nil
		}
		return nil, 0, 0, 0, fmt.Errorf("read provenance snapshot: %w", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, 0, int64(len(raw)), 0, nil
	}
	var snap provenanceSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, 0, int64(len(raw)), 0, fmt.Errorf("decode provenance snapshot: %w", err)
	}
	if snap.SchemaVersion != provenanceSnapshotSchemaVersion {
		return nil, 0, int64(len(raw)), 0, fmt.Errorf("unsupported provenance snapshot schema_version=%d", snap.SchemaVersion)
	}

	type candidate struct {
		key digest
		rec sigOwnerRecord
	}
	cands := make([]candidate, 0, min(len(snap.Entries), maxSigOwnerEntries))
	var maxSeq uint64
	for _, e := range snap.Entries {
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
			if targetRules != nil && !targetRules.matches(o.AuthID, o.Model) {
				continue
			}
			dup := false
			for i := range owners {
				if owners[i].authID == o.AuthID && owners[i].targetFormat == o.TargetFormat && owners[i].model == o.Model {
					if exp.After(owners[i].expires) {
						owners[i].expires = exp
					}
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			if len(owners) >= maxOwnersPerSig {
				victim := 0
				for i := 1; i < len(owners); i++ {
					if owners[i].expires.Before(owners[victim].expires) {
						victim = i
					}
				}
				if exp.After(owners[victim].expires) {
					owners[victim] = sigOwnerScope{authID: o.AuthID, targetFormat: o.TargetFormat, model: o.Model, expires: exp}
				}
			} else {
				owners = append(owners, sigOwnerScope{authID: o.AuthID, targetFormat: o.TargetFormat, model: o.Model, expires: exp})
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
	if len(cands) > maxSigOwnerEntries {
		sort.Slice(cands, func(i, j int) bool {
			return cands[i].rec.seq > cands[j].rec.seq
		})
		cands = cands[:maxSigOwnerEntries]
	}
	out := make(map[digest]sigOwnerRecord, len(cands))
	for _, c := range cands {
		out[c.key] = c.rec
	}
	return out, maxSeq, int64(len(raw)), len(out), nil
}

func mergeLoadedProvenanceLocked(loaded map[digest]sigOwnerRecord, maxSeq uint64, now time.Time) int {
	if len(loaded) == 0 {
		return 0
	}
	if sigOwner == nil {
		sigOwner = map[digest]sigOwnerRecord{}
	}
	if maxSeq > lruSeq {
		lruSeq = maxSeq
	}
	mergedCount := 0
	for k, incoming := range loaded {
		existing, exists := sigOwner[k]
		if !exists {
			if len(sigOwner) >= maxSigOwnerEntries {
				evictOldestSigOwnerLocked(now)
			}
			if incoming.seq == 0 {
				lruSeq++
				incoming.seq = lruSeq
			}
			sigOwner[k] = incoming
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
			sigOwner[k] = existing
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
	entries, maxSeq, fileBytes, _, err := loadProvenanceSnapshot(path, targetRules, maxExp, now)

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
	if len(entries) == 0 {
		return
	}
	merged := mergeLoadedProvenanceLocked(entries, maxSeq, now)
	if merged > 0 {
		provLoadedCount = merged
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
			// On Windows, replacing an existing file can fail if attributes/locks collide;
			// remove the old snapshot only as a Windows fallback and retry rename.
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
	entries := make([]persistedSigOwnerEntry, 0, len(sigOwner))
	for k, rec := range sigOwner {
		owners := make([]persistedOwnerScope, 0, len(rec.owners))
		for _, o := range rec.owners {
			if !now.Before(o.expires) {
				continue
			}
			owners = append(owners, persistedOwnerScope{
				AuthID:       o.authID,
				TargetFormat: o.targetFormat,
				Model:        o.model,
				ExpiresUnix:  o.expires.Unix(),
			})
		}
		if len(owners) == 0 {
			continue
		}
		entries = append(entries, persistedSigOwnerEntry{
			DigestHex: hex.EncodeToString(k[:]),
			Seq:       rec.seq,
			Owners:    owners,
		})
	}
	mu.Unlock()

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Seq != entries[j].Seq {
			return entries[i].Seq < entries[j].Seq
		}
		return entries[i].DigestHex < entries[j].DigestHex
	})
	snap := provenanceSnapshot{
		SchemaVersion: provenanceSnapshotSchemaVersion,
		SavedAt:       now.UTC().Format(time.RFC3339),
		Entries:       entries,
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
