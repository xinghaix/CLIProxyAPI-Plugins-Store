package app

import (
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type EventDomain uint8

const (
	DomainUsage EventDomain = 1 << iota
	DomainInspection
	DomainPrices
	DomainActions
	DomainWindowKeeper
	DomainConfig
	DomainAll = DomainUsage | DomainInspection | DomainPrices | DomainActions | DomainWindowKeeper | DomainConfig
)

const (
	defaultEventsWaitTimeout = 20 * time.Second
	maxEventsWaitTimeout     = 25 * time.Second
	maxEventsWaiters         = 32
	eventsBusyRetryAfterMS   = 2000
)

var (
	minEventsWaitTimeout   = 1 * time.Second
	eventsWaitCoalesce     = 200 * time.Millisecond
)

type EventRevision struct {
	Seq             uint64 `json:"seq"`
	UsageSeq        uint64 `json:"usage_seq"`
	InspectionSeq   uint64 `json:"inspection_seq"`
	PricesSeq       uint64 `json:"prices_seq"`
	ActionsSeq      uint64 `json:"actions_seq"`
	WindowKeeperSeq uint64 `json:"window_keeper_seq"`
	ConfigSeq       uint64 `json:"config_seq"`
}

type EventsWaitResponse struct {
	Changed      bool          `json:"changed"`
	Reset        bool          `json:"reset,omitempty"`
	Reason       string        `json:"reason"`
	RetryAfterMS int64         `json:"retry_after_ms,omitempty"`
	Revision     EventRevision `json:"revision"`
	Domains      []string      `json:"domains,omitempty"`
}

type ContextWaitFunc func(callbackID string, timeoutMS int64) (pluginapi.HostContextWaitResponse, error)

type contextWaitOutcome struct {
	resp pluginapi.HostContextWaitResponse
	err  error
}

type EventHub struct {
	mu           sync.Mutex
	seq          uint64
	usage        uint64
	inspection   uint64
	prices       uint64
	actions      uint64
	windowKeeper uint64
	config       uint64
	stopped      bool
	subs         map[chan struct{}]struct{}
}

func NewEventHub() *EventHub {
	return &EventHub{
		seq:          1,
		usage:        1,
		inspection:   1,
		prices:       1,
		actions:      1,
		windowKeeper: 1,
		config:       1,
		subs:         make(map[chan struct{}]struct{}),
	}
}

func (h *EventHub) Snapshot() EventRevision {
	if h == nil {
		return EventRevision{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.snapshotLocked()
}

func (h *EventHub) snapshotLocked() EventRevision {
	return EventRevision{
		Seq:             h.seq,
		UsageSeq:        h.usage,
		InspectionSeq:   h.inspection,
		PricesSeq:       h.prices,
		ActionsSeq:      h.actions,
		WindowKeeperSeq: h.windowKeeper,
		ConfigSeq:       h.config,
	}
}

func (h *EventHub) wakeAllLocked() {
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (h *EventHub) Publish(mask EventDomain) {
	if h == nil || mask == 0 {
		return
	}
	h.mu.Lock()
	h.seq++
	if mask&DomainUsage != 0 {
		h.usage = h.seq
	}
	if mask&DomainInspection != 0 {
		h.inspection = h.seq
	}
	if mask&DomainPrices != 0 {
		h.prices = h.seq
	}
	if mask&DomainActions != 0 {
		h.actions = h.seq
	}
	if mask&DomainWindowKeeper != 0 {
		h.windowKeeper = h.seq
	}
	if mask&DomainConfig != 0 {
		h.config = h.seq
	}
	if len(h.subs) > 0 {
		h.wakeAllLocked()
	}
	h.mu.Unlock()
}

func (h *EventHub) NotifyShutdown() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.stopped = true
	if len(h.subs) > 0 {
		h.wakeAllLocked()
	}
	h.mu.Unlock()
}

func (h *EventHub) changedDomainsSince(rev EventRevision, since uint64, mask EventDomain) ([]string, bool) {
	if since == 0 {
		return nil, false
	}
	if since > rev.Seq {
		return eventDomainNames(mask), true
	}
	var out []string
	if mask&DomainUsage != 0 && rev.UsageSeq > since {
		out = append(out, "usage")
	}
	if mask&DomainInspection != 0 && rev.InspectionSeq > since {
		out = append(out, "inspection")
	}
	if mask&DomainPrices != 0 && rev.PricesSeq > since {
		out = append(out, "prices")
	}
	if mask&DomainActions != 0 && rev.ActionsSeq > since {
		out = append(out, "actions")
	}
	if mask&DomainWindowKeeper != 0 && rev.WindowKeeperSeq > since {
		out = append(out, "window_keeper")
	}
	if mask&DomainConfig != 0 && rev.ConfigSeq > since {
		out = append(out, "config")
	}
	return out, false
}

func eventDomainNames(mask EventDomain) []string {
	var out []string
	if mask&DomainUsage != 0 {
		out = append(out, "usage")
	}
	if mask&DomainInspection != 0 {
		out = append(out, "inspection")
	}
	if mask&DomainPrices != 0 {
		out = append(out, "prices")
	}
	if mask&DomainActions != 0 {
		out = append(out, "actions")
	}
	if mask&DomainWindowKeeper != 0 {
		out = append(out, "window_keeper")
	}
	if mask&DomainConfig != 0 {
		out = append(out, "config")
	}
	return out
}

func ParseEventDomainMask(raw string) EventDomain {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DomainAll
	}
	var mask EventDomain
	for _, part := range strings.Split(raw, ",") {
		switch strings.ToLower(strings.TrimSpace(part)) {
		case "usage", "monitoring", "dashboard":
			mask |= DomainUsage
		case "inspection", "codex_inspection":
			mask |= DomainInspection
		case "prices", "model_prices", "price_sync":
			mask |= DomainPrices
		case "actions", "auto_ban", "candidates":
			mask |= DomainActions
		case "window_keeper", "windowkeeper":
			mask |= DomainWindowKeeper
		case "config", "settings", "masters":
			mask |= DomainConfig
		case "all", "*":
			mask |= DomainAll
		}
	}
	if mask == 0 {
		return DomainAll
	}
	return mask
}

func ParseEventsWaitTimeout(query url.Values) time.Duration {
	if rawMS := strings.TrimSpace(query.Get("timeout_ms")); rawMS != "" {
		if ms, err := strconv.ParseInt(rawMS, 10, 64); err == nil {
			return clampEventsWaitTimeout(time.Duration(ms) * time.Millisecond)
		}
	}
	if rawSec := strings.TrimSpace(query.Get("timeout")); rawSec != "" {
		if sec, err := strconv.ParseInt(rawSec, 10, 64); err == nil {
			return clampEventsWaitTimeout(time.Duration(sec) * time.Second)
		}
	}
	return defaultEventsWaitTimeout
}

func clampEventsWaitTimeout(d time.Duration) time.Duration {
	if d < minEventsWaitTimeout {
		return minEventsWaitTimeout
	}
	if d > maxEventsWaitTimeout {
		return maxEventsWaitTimeout
	}
	return d
}

func (h *EventHub) Wait(since uint64, mask EventDomain, timeout time.Duration, hostCallbackID string, contextWait ContextWaitFunc) EventsWaitResponse {
	if h == nil {
		return EventsWaitResponse{Changed: false, Reason: "shutdown"}
	}
	if mask == 0 {
		mask = DomainAll
	}
	timeout = clampEventsWaitTimeout(timeout)

	h.mu.Lock()
	rev := h.snapshotLocked()
	if h.stopped {
		h.mu.Unlock()
		return EventsWaitResponse{Changed: false, Reason: "shutdown", Revision: rev}
	}
	if since == 0 {
		h.mu.Unlock()
		return EventsWaitResponse{Changed: false, Reason: "sync", Revision: rev}
	}
	if domains, wasReset := h.changedDomainsSince(rev, since, mask); len(domains) > 0 {
		h.mu.Unlock()
		return EventsWaitResponse{Changed: true, Reset: wasReset, Reason: "changed", Revision: rev, Domains: domains}
	}
	if len(h.subs) >= maxEventsWaiters {
		h.mu.Unlock()
		return EventsWaitResponse{
			Changed:      false,
			Reason:       "busy",
			RetryAfterMS: eventsBusyRetryAfterMS,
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

	var hostCh <-chan contextWaitOutcome
	if cbID := strings.TrimSpace(hostCallbackID); cbID != "" && contextWait != nil {
		ch := make(chan contextWaitOutcome, 1)
		hostCh = ch
		waitMS := timeout.Milliseconds()
		if waitMS <= 0 {
			waitMS = 1
		}
		go func(id string, ms int64) {
			resp, err := contextWait(id, ms)
			ch <- contextWaitOutcome{resp: resp, err: err}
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
					return EventsWaitResponse{Changed: false, Reason: "canceled", Revision: h.Snapshot()}
				}
				hostCh = nil
				continue
			}
			if outcome.resp.Done {
				return EventsWaitResponse{Changed: false, Reason: "canceled", Revision: h.Snapshot()}
			}
			if outcome.resp.TimedOut {
				return EventsWaitResponse{Changed: false, Reason: "timeout", Revision: h.Snapshot()}
			}
			hostCh = nil
		case <-timer.C:
			return EventsWaitResponse{Changed: false, Reason: "timeout", Revision: h.Snapshot()}
		case <-wakeCh:
			h.mu.Lock()
			rev = h.snapshotLocked()
			stopped := h.stopped
			h.mu.Unlock()
			if stopped {
				return EventsWaitResponse{Changed: false, Reason: "shutdown", Revision: rev}
			}
			domains, wasReset := h.changedDomainsSince(rev, since, mask)
			if len(domains) == 0 {
				continue
			}
			if coalesce := eventsWaitCoalesce; coalesce > 0 {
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
								return EventsWaitResponse{Changed: false, Reason: "shutdown", Revision: revNow}
							}
						case outcome := <-hostCh:
							ct.Stop()
							if outcome.err == nil && outcome.resp.Done {
								return EventsWaitResponse{Changed: false, Reason: "canceled", Revision: h.Snapshot()}
							}
							break coalesceLoop
						}
					}
				}
			}
			finalRev := h.Snapshot()
			finalDomains, finalReset := h.changedDomainsSince(finalRev, since, mask)
			if len(finalDomains) == 0 {
				finalDomains = domains
				finalReset = wasReset
			}
			return EventsWaitResponse{
				Changed:  true,
				Reset:    finalReset,
				Reason:   "changed",
				Revision: finalRev,
				Domains:  finalDomains,
			}
		}
	}
}

func (r *Runtime) SetContextWait(fn ContextWaitFunc) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.contextWait = fn
	r.mu.Unlock()
}

func (r *Runtime) EventRevision() EventRevision {
	if r == nil || r.events == nil {
		return EventRevision{}
	}
	return r.events.Snapshot()
}

func (r *Runtime) PublishEvent(mask EventDomain) {
	if r == nil || r.events == nil {
		return
	}
	r.events.Publish(mask)
}

func (r *Runtime) WaitEvents(since uint64, mask EventDomain, timeout time.Duration, hostCallbackID string) EventsWaitResponse {
	if r == nil || r.events == nil || r.closed.Load() {
		return EventsWaitResponse{Changed: false, Reason: "shutdown"}
	}
	r.mu.Lock()
	cw := r.contextWait
	r.mu.Unlock()
	return r.events.Wait(since, mask, timeout, hostCallbackID, cw)
}
