package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type changeDomain uint8

const (
	domainEvents changeDomain = 1 << iota
	domainCache
	domainConfig
	domainAll = domainEvents | domainCache | domainConfig
)

const (
	defaultLongPollTimeout = 20 * time.Second
	maxLongPollTimeout     = 25 * time.Second
	maxLongPollWaiters     = 32
	busyRetryAfterMS       = 2000
)

var (
	minLongPollTimeout    = 1 * time.Second
	longPollCoalesceDelay = 150 * time.Millisecond
	waitHostContext       = callHostContextWait
)

type changeRevision struct {
	Seq       uint64 `json:"seq"`
	EventsSeq uint64 `json:"events_seq"`
	CacheSeq  uint64 `json:"cache_seq"`
	ConfigSeq uint64 `json:"config_seq"`
}

type eventsWaitResponse struct {
	Changed      bool           `json:"changed"`
	Reset        bool           `json:"reset,omitempty"`
	Reason       string         `json:"reason"`
	RetryAfterMS int64          `json:"retry_after_ms,omitempty"`
	Revision     changeRevision `json:"revision"`
	Domains      []string       `json:"domains,omitempty"`
}

type hostContextWaitOutcome struct {
	resp pluginapi.HostContextWaitResponse
	err  error
}

type changeHub struct {
	mu      sync.Mutex
	seq     uint64
	events  uint64
	cache   uint64
	config  uint64
	stopped bool
	subs    map[chan struct{}]struct{}
}

func newChangeHub() *changeHub {
	return &changeHub{
		seq:    1,
		events: 1,
		cache:  1,
		config: 1,
		subs:   make(map[chan struct{}]struct{}),
	}
}

var mgmtHub = newChangeHub()

func (h *changeHub) snapshot() changeRevision {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.snapshotLocked()
}

func (h *changeHub) snapshotLocked() changeRevision {
	return changeRevision{
		Seq:       h.seq,
		EventsSeq: h.events,
		CacheSeq:  h.cache,
		ConfigSeq: h.config,
	}
}

func (h *changeHub) wakeAllLocked() {
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (h *changeHub) publish(mask changeDomain) {
	if mask == 0 {
		return
	}
	h.mu.Lock()
	h.seq++
	if mask&domainEvents != 0 {
		h.events = h.seq
	}
	if mask&domainCache != 0 {
		h.cache = h.seq
	}
	if mask&domainConfig != 0 {
		h.config = h.seq
	}
	if len(h.subs) > 0 {
		h.wakeAllLocked()
	}
	h.mu.Unlock()
}

func (h *changeHub) notifyShutdown() {
	h.mu.Lock()
	h.stopped = true
	if len(h.subs) > 0 {
		h.wakeAllLocked()
	}
	h.mu.Unlock()
}

func (h *changeHub) rearm() {
	h.mu.Lock()
	h.stopped = false
	h.mu.Unlock()
}

func (h *changeHub) changedDomainsSince(rev changeRevision, since uint64, mask changeDomain) ([]string, bool) {
	if since == 0 {
		return nil, false
	}
	if since > rev.Seq {
		return domainNames(mask), true
	}
	var out []string
	if mask&domainEvents != 0 && rev.EventsSeq > since {
		out = append(out, "events")
	}
	if mask&domainCache != 0 && rev.CacheSeq > since {
		out = append(out, "cache")
	}
	if mask&domainConfig != 0 && rev.ConfigSeq > since {
		out = append(out, "config")
	}
	return out, false
}

func domainNames(mask changeDomain) []string {
	var out []string
	if mask&domainEvents != 0 {
		out = append(out, "events")
	}
	if mask&domainCache != 0 {
		out = append(out, "cache")
	}
	if mask&domainConfig != 0 {
		out = append(out, "config")
	}
	return out
}

func parseDomainMask(raw string) changeDomain {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return domainAll
	}
	var mask changeDomain
	for _, part := range strings.Split(raw, ",") {
		switch strings.ToLower(strings.TrimSpace(part)) {
		case "events", "event":
			mask |= domainEvents
		case "cache", "runtime", "provenance":
			mask |= domainCache
		case "config", "rules":
			mask |= domainConfig
		case "all", "*":
			mask |= domainAll
		}
	}
	if mask == 0 {
		return domainAll
	}
	return mask
}

func parseLongPollTimeout(query url.Values) time.Duration {
	if rawMS := strings.TrimSpace(query.Get("timeout_ms")); rawMS != "" {
		if ms, err := strconv.ParseInt(rawMS, 10, 64); err == nil {
			return clampLongPollTimeout(time.Duration(ms) * time.Millisecond)
		}
	}
	if rawSec := strings.TrimSpace(query.Get("timeout")); rawSec != "" {
		if sec, err := strconv.ParseInt(rawSec, 10, 64); err == nil {
			return clampLongPollTimeout(time.Duration(sec) * time.Second)
		}
	}
	return defaultLongPollTimeout
}

func clampLongPollTimeout(d time.Duration) time.Duration {
	if d < minLongPollTimeout {
		return minLongPollTimeout
	}
	if d > maxLongPollTimeout {
		return maxLongPollTimeout
	}
	return d
}

func parseUint64Query(query url.Values, key string) uint64 {
	raw := strings.TrimSpace(query.Get(key))
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func (h *changeHub) wait(since uint64, mask changeDomain, timeout time.Duration, hostCallbackID string) eventsWaitResponse {
	if mask == 0 {
		mask = domainAll
	}
	timeout = clampLongPollTimeout(timeout)

	h.mu.Lock()
	rev := h.snapshotLocked()
	if h.stopped {
		h.mu.Unlock()
		return eventsWaitResponse{Changed: false, Reason: "shutdown", Revision: rev}
	}
	if since == 0 {
		h.mu.Unlock()
		return eventsWaitResponse{Changed: false, Reason: "sync", Revision: rev}
	}
	if domains, wasReset := h.changedDomainsSince(rev, since, mask); len(domains) > 0 {
		h.mu.Unlock()
		return eventsWaitResponse{Changed: true, Reset: wasReset, Reason: "changed", Revision: rev, Domains: domains}
	}
	if len(h.subs) >= maxLongPollWaiters {
		h.mu.Unlock()
		return eventsWaitResponse{
			Changed:      false,
			Reason:       "busy",
			RetryAfterMS: busyRetryAfterMS,
			Revision:     rev,
		}
	}
	wakeCh := make(chan struct{}, 1)
	if h.subs == nil {
		h.subs = make(map[chan struct{}]struct{})
	}
	h.subs[wakeCh] = struct{}{}
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.subs, wakeCh)
		h.mu.Unlock()
	}()

	var hostCh <-chan hostContextWaitOutcome
	if cbID := strings.TrimSpace(hostCallbackID); cbID != "" && waitHostContext != nil {
		ch := make(chan hostContextWaitOutcome, 1)
		hostCh = ch
		waitMS := timeout.Milliseconds()
		if waitMS <= 0 {
			waitMS = 1
		}
		go func(id string, ms int64) {
			resp, err := waitHostContext(id, ms)
			ch <- hostContextWaitOutcome{resp: resp, err: err}
		}(cbID, waitMS)
	}

	deadline := time.Now().Add(timeout)
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		select {
		case outcome := <-hostCh:
			if outcome.err != nil {
				lower := strings.ToLower(outcome.err.Error())
				if strings.Contains(lower, "closed") || strings.Contains(lower, "canceled") || strings.Contains(lower, "cancelled") {
					return eventsWaitResponse{Changed: false, Reason: "canceled", Revision: h.snapshot()}
				}
				hostCh = nil
				continue
			}
			if outcome.resp.Done {
				return eventsWaitResponse{Changed: false, Reason: "canceled", Revision: h.snapshot()}
			}
			if outcome.resp.TimedOut {
				return eventsWaitResponse{Changed: false, Reason: "timeout", Revision: h.snapshot()}
			}
			hostCh = nil
		case <-timer.C:
			return eventsWaitResponse{Changed: false, Reason: "timeout", Revision: h.snapshot()}
		case <-wakeCh:
			h.mu.Lock()
			rev = h.snapshotLocked()
			stopped := h.stopped
			h.mu.Unlock()
			if stopped {
				return eventsWaitResponse{Changed: false, Reason: "shutdown", Revision: rev}
			}
			domains, wasReset := h.changedDomainsSince(rev, since, mask)
			if len(domains) == 0 {
				continue
			}
			// Coalesce burst mutations into one wakeup while staying responsive to disconnect/shutdown.
			if coalesce := longPollCoalesceDelay; coalesce > 0 {
				if remaining := time.Until(deadline); remaining > 0 {
					if coalesce > remaining {
						coalesce = remaining
					}
					ct := time.NewTimer(coalesce)
				coalesceLoop:
					for {
						select {
						case <-ct.C:
							break coalesceLoop
						case <-wakeCh:
							h.mu.Lock()
							stoppedNow := h.stopped
							revNow := h.snapshotLocked()
							h.mu.Unlock()
							if stoppedNow {
								ct.Stop()
								return eventsWaitResponse{Changed: false, Reason: "shutdown", Revision: revNow}
							}
						case outcome := <-hostCh:
							ct.Stop()
							if outcome.err == nil && outcome.resp.Done {
								return eventsWaitResponse{Changed: false, Reason: "canceled", Revision: h.snapshot()}
							}
							break coalesceLoop
						}
					}
				}
			}
			finalRev := h.snapshot()
			finalDomains, finalReset := h.changedDomainsSince(finalRev, since, mask)
			if len(finalDomains) == 0 {
				finalDomains = domains
				finalReset = wasReset
			}
			return eventsWaitResponse{
				Changed:  true,
				Reset:    finalReset,
				Reason:   "changed",
				Revision: finalRev,
				Domains:  finalDomains,
			}
		}
	}
}

func domainForDiagEvent(event string) changeDomain {
	switch event {
	case "captured", "cache_evicted", "cache_expired", "provenance_recorded", "provenance_loaded", "provenance_flushed", "provenance_load_error", "provenance_flush_error", "signature_revoked", "cache_full", "inflight_limit":
		return domainEvents | domainCache
	case "reconfigured":
		return domainEvents | domainConfig
	default:
		return domainEvents
	}
}

func callHostContextWait(callbackID string, timeoutMS int64) (pluginapi.HostContextWaitResponse, error) {
	raw, err := callHost(pluginabi.MethodHostContextWait, pluginapi.HostContextWaitRequest{
		HostCallbackID: callbackID,
		TimeoutMS:      timeoutMS,
	})
	if err != nil {
		return pluginapi.HostContextWaitResponse{}, err
	}
	var resp pluginapi.HostContextWaitResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return pluginapi.HostContextWaitResponse{}, fmt.Errorf("decode host.context.wait: %w", err)
	}
	return resp, nil
}
