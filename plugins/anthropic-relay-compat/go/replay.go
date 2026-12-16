package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"log"
	"maps"
	"sync"
	"time"
)

type obj = map[string]any
type digest = [32]byte
type attempt struct {
	link    *translation
	stream  bool
	prefix  digest
	expires time.Time
	events  []byte
	scanned int
}

// Separate budgets for retained SSE buffers and encoded signed blocks.
const retainedBudget = 32 << 20

type entry struct {
	expires time.Time
	signed  []byte
}

var mu sync.Mutex
var active map[string]*attempt
var saved map[digest]entry
var rules ruleSet

var diagnostics bool

// Called under mu; only constant event names and a request correlation digest.
func trace(id, event string) {
	if diagnostics {
		d := sha256.Sum256([]byte(id))
		log.Printf("anthropic-relay-compat request=%x event=%s", d[:6], event)
	}
}

var limit limits

func (l limits) responseBytes() int { return int(l.KiB) << 10 }

func reset(next ruleSet, cfg config) {
	mu.Lock()
	defer mu.Unlock()
	rules = next
	diagnostics = cfg.Diagnostics
	limit = cfg.Limits
	active = map[string]*attempt{}
	saved = map[digest]entry{}
}
func hash(v any) digest { b, _ := json.Marshal(v); return sha256.Sum256(b) }
func decode(b []byte, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return json.Valid(b) && dec.Decode(v) == nil
}
func after(r pluginapi.RequestInterceptRequest) []byte {
	mu.Lock()
	defer mu.Unlock()
	delete(active, r.RequestID)
	id, _ := r.Metadata["selected_auth_index"].(string)
	reason := ""
	switch {
	case r.Metadata["_count_tokens_operation"] == true:
		reason = "ineligible_count_tokens"
	case r.ToFormat != "claude":
		reason = "ineligible_target_format"
	case r.RequestID == "":
		reason = "ineligible_request_id"
	case r.CallerScope == "":
		reason = "ineligible_caller_scope"
	case len(r.Body) > 4<<20:
		reason = "ineligible_body_size"
	}
	if reason != "" {
		trace(r.RequestID, reason)
		return nil
	}
	if !rules.matches(id, r.Model) {
		trace(r.RequestID, "rule_miss")
		return nil
	}
	trace(r.RequestID, "rule_hit")
	now := time.Now()
	for k, v := range active {
		if !now.Before(v.expires) {
			trace(k, "capture_expired")
			delete(active, k)
		}
	}
	cacheRemaining(r.RequestID, now)
	var body obj
	if !decode(r.Body, &body) || body == nil {
		return nil
	}
	scope := hash([]any{id, r.Model, r.CallerScope, r.SourceFormat, body["metadata"]})
	a := &attempt{stream: r.Stream, expires: now.Add(limit.Timeout)}
	if len(active) < 16 {
		active[r.RequestID] = a
	} else {
		trace(r.RequestID, "inflight_limit")
		if r.SourceFormat != "claude" {
			return nil
		}
	}
	if r.SourceFormat != "claude" {
		return bridge(r, body, a, scope)
	}
	return replay(r.RequestID, body, a, scope)
}
func replay(requestID string, body obj, a *attempt, scope digest) []byte {
	msgs, ok := body["messages"].([]any)
	if !ok {
		delete(active, requestID)
		return nil
	}
	prefix := hash([]any{scope, body["metadata"], stable(body["system"]), stable(body["tools"])})
	changed := false
	miss := false
	for i, raw := range msgs {
		m, ok := raw.(obj)
		if !ok {
			return nil
		}
		keyMsg := maps.Clone(m)
		keyMsg["content"] = stable(m["content"])
		prefix = hash([]any{prefix, keyMsg})
		if m["role"] != "assistant" || i+1 >= len(msgs) {
			continue
		}
		v, ok := saved[prefix]
		if ok && !time.Now().Before(v.expires) {
			delete(saved, prefix)
			trace(requestID, "cache_expired")
			ok = false
		}
		if !ok {
			miss = true
			continue
		}
		next, _ := msgs[i+1].(obj)
		results, _ := next["content"].([]any)
		blocks, _ := m["content"].([]any)
		if next["role"] != "user" || len(blocks) == 0 {
			continue
		}
		trace(requestID, "cache_hit")
		if complete(blocks, results) {
			var signed []any
			if !decode(v.signed, &signed) {
				continue
			}
			m["content"] = append(signed, blocks...)
			changed = true
		} else {
			trace(requestID, "result_mismatch")
		}
	}
	if miss {
		trace(requestID, "cache_miss")
	}
	a.prefix = prefix
	if changed {
		trace(requestID, "restored")
		out, _ := json.Marshal(body)
		return out
	}
	return nil
}

// Cache placement can move between turns. Never strip fields inside tool inputs.
func stable(v any) any {
	blocks, ok := v.([]any)
	if !ok {
		return v
	}
	out := make([]any, len(blocks))
	copy(out, blocks)
	for i, b := range blocks {
		if m, ok := b.(obj); ok {
			// SDKs may omit the default direct caller when rebuilding tool history.
			caller, _ := m["caller"].(obj)
			direct := m["type"] == "tool_use" && len(caller) == 1 && caller["type"] == "direct"
			if _, has := m["cache_control"]; has || direct {
				c := maps.Clone(m)
				delete(c, "cache_control")
				if direct {
					delete(c, "caller")
				}
				out[i] = c
			}
		}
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

// An SSE event header or tool argument containing message_stop is not a stop.
func (a *attempt) stopped() bool {
	for {
		line, _, ok := bytes.Cut(a.events[a.scanned:], []byte("\n"))
		if !ok {
			return false
		}
		a.scanned += len(line) + 1
		if bytes.HasPrefix(line, []byte("data:")) && bytes.Contains(line, []byte("message_stop")) {
			var e struct{ Type string }
			if decode(line[5:], &e) && e.Type == "message_stop" {
				return true
			}
		}
	}
}
func capture(id string, b []byte, stream bool) {
	mu.Lock()
	defer mu.Unlock()
	if a := active[id]; a != nil && a.link == nil {
		captureLocked(id, a, b, stream)
	}
}
func cacheRemaining(id string, now time.Time) int {
	remaining := retainedBudget
	for k, v := range saved {
		if !now.Before(v.expires) {
			delete(saved, k)
			trace(id, "cache_expired")
			continue
		}
		remaining -= cap(v.signed)
	}
	return remaining
}

func rejectCapture(id string, a *attempt, n int) bool {
	switch {
	case !time.Now().Before(a.expires):
		trace(id, "capture_timeout")
	case n > limit.responseBytes()-len(a.events):
		trace(id, "capture_oversize")
	default:
		return false
	}
	delete(active, id)
	return true
}
func captureLocked(id string, a *attempt, b []byte, stream bool) {
	if a.stream != stream {
		return
	}
	if rejectCapture(id, a, len(b)) {
		return
	}
	if stream {
		if need := len(a.events) + len(b); need > cap(a.events) {
			// Charge capacity, not just current length. Avoid append overallocating past the budget.
			available := retainedBudget
			for _, other := range active {
				if other != a {
					available -= cap(other.events)
				}
			}
			if need > available {
				delete(active, id)
				trace(id, "capture_budget")
				return
			}
			capacity := min(available, limit.responseBytes(), max(need, 2*cap(a.events)))
			buf := make([]byte, len(a.events), capacity)
			copy(buf, a.events)
			a.events = buf
		}
		a.events = append(a.events, b...)
		if !a.stopped() {
			return
		}
	}
	delete(active, id)

	var blocks []any
	if stream {
		blocks = parse(a.events)
	} else {
		var msg struct {
			Type, Role string
			Stop       string `json:"stop_reason"`
			Content    []any
		}
		if decode(b, &msg) && msg.Type == "message" && msg.Role == "assistant" && msg.Stop == "tool_use" {
			blocks = msg.Content
		}
	}
	signed, visible := split(blocks)
	if len(signed) == 0 {
		trace(id, "no_signed_tool")
		return
	}
	key := hash([]any{a.prefix, obj{"role": "assistant", "content": stable(visible)}})
	now := time.Now()
	remaining := cacheRemaining(id, now)
	if _, exists := saved[key]; exists {
		delete(saved, key)
		trace(id, "ambiguous")
		return
	}
	raw, err := json.Marshal(signed)
	if err != nil || len(saved) >= 128 || cap(raw) > remaining {
		trace(id, "cache_full")
		return
	}
	trace(id, "captured")
	saved[key] = entry{now.Add(limit.TTL), raw}
}

func split(blocks []any) ([]any, []any) {
	tools := map[string]bool{}
	n := 0
	for i, raw := range blocks {
		b, _ := raw.(obj)
		switch b["type"] {
		case "thinking":
			sig, _ := b["signature"].(string)
			_, ok := b["thinking"].(string)
			if !ok || sig == "" || i != n {
				return nil, nil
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
	return blocks[:n:n], blocks[n:]
}
func parse(data []byte) []any {
	var blocks []any
	var block obj
	var input, thinking, sig, text bytes.Buffer
	started := false
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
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
			return nil
		}
		switch e.Type {
		case "message_start":
			if started {
				return nil
			}
			started = true
		case "content_block_start":
			if !started || block != nil || e.Block == nil || e.Index != len(blocks) {
				return nil
			}
			block = e.Block
			input.Reset()
			thinking.Reset()
			sig.Reset()
			text.Reset()
			if s, _ := block["thinking"].(string); s != "" {
				thinking.WriteString(s)
			}
			if s, _ := block["signature"].(string); s != "" {
				sig.WriteString(s)
			}
			if s, _ := block["text"].(string); s != "" {
				text.WriteString(s)
			}
		case "content_block_delta":
			if block == nil || e.Index != len(blocks) {
				return nil
			}
			switch e.Delta.Type {
			case "thinking_delta":
				thinking.WriteString(e.Delta.Thinking)
			case "signature_delta":
				sig.WriteString(e.Delta.Signature)
			case "text_delta":
				text.WriteString(e.Delta.Text)
			case "input_json_delta":
				input.WriteString(e.Delta.Input)
			default:
				return nil
			}
		case "content_block_stop":
			if block == nil || e.Index != len(blocks) {
				return nil
			}
			switch block["type"] {
			case "thinking":
				block["thinking"] = thinking.String()
				block["signature"] = sig.String()
			case "text":
				block["text"] = text.String()
			case "tool_use":
				if input.Len() > 0 {
					var args obj
					if !decode(input.Bytes(), &args) {
						return nil
					}
					block["input"] = args
				}
			default:
				return nil
			}
			blocks = append(blocks, block)
			block = nil
		case "message_stop":
			if block == nil {
				return blocks
			}
			return nil
		case "ping", "message_delta":
		default:
			return nil
		}
	}
	return nil
}
