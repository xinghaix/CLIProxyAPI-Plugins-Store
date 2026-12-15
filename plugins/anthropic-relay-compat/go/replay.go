package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"sync"
	"time"
)

type obj = map[string]any
type digest = [32]byte
type attempt struct {
	prefix  digest
	expires time.Time
	events  []byte
}
type entry struct {
	expires time.Time
	signed  []any
}

var mu sync.Mutex
var active map[string]*attempt
var saved map[digest]entry
var index, model string

func reset(id, m string) {
	mu.Lock()
	defer mu.Unlock()
	index, model = id, m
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
	if id == "" || id != index || r.Model == "" || r.Model != model || r.SourceFormat != "claude" || r.ToFormat != "claude" || r.RequestID == "" || r.CallerScope == "" || !r.Stream || len(r.Body) > 4<<20 {
		return nil
	}
	var body obj
	if !decode(r.Body, &body) {
		return nil
	}
	msgs, ok := body["messages"].([]any)
	if !ok {
		return nil
	}
	now := time.Now()
	for k, v := range active {
		if now.After(v.expires) {
			delete(active, k)
		}
	}
	for k, v := range saved {
		if now.After(v.expires) {
			delete(saved, k)
		}
	}
	prefix := hash([]any{id, model, r.CallerScope, body["system"], body["tools"]})
	changed := false
	for i, raw := range msgs {
		m, ok := raw.(obj)
		if !ok {
			return nil
		}
		prefix = hash([]any{prefix, m})
		if m["role"] != "assistant" || i+1 >= len(msgs) {
			continue
		}
		v, ok := saved[prefix]
		if !ok {
			continue
		}
		next, _ := msgs[i+1].(obj)
		results, _ := next["content"].([]any)
		blocks, _ := m["content"].([]any)
		if next["role"] != "user" || len(blocks) == 0 {
			continue
		}
		tool, _ := blocks[len(blocks)-1].(obj)
		for _, x := range results {
			b, _ := x.(obj)
			if b["type"] == "tool_result" && b["tool_use_id"] == tool["id"] {
				m["content"] = append(append([]any{}, v.signed...), blocks...)
				changed = true
				break
			}
		}
	}
	if len(active) < 16 {
		active[r.RequestID] = &attempt{prefix: prefix, expires: now.Add(2 * time.Minute)}
	}
	if changed {
		out, _ := json.Marshal(body)
		return out
	}
	return nil
}
func chunk(id string, b []byte) {
	mu.Lock()
	defer mu.Unlock()
	a := active[id]
	if a == nil {
		return
	}
	if len(a.events)+len(b) > 256<<10 || time.Now().After(a.expires) {
		delete(active, id)
		return
	}
	a.events = append(a.events, b...)
	if !bytes.Contains(b, []byte("message_stop")) {
		return
	}
	delete(active, id)
	if len(saved) >= 128 {
		return
	}
	signed, visible := parse(a.events)
	if len(signed) == 0 {
		return
	}
	key := hash([]any{a.prefix, obj{"role": "assistant", "content": visible}})
	if _, exists := saved[key]; exists {
		delete(saved, key)
		return
	}
	saved[key] = entry{time.Now().Add(5 * time.Minute), signed}
}

// Only leading signed thinking, optional text and one final tool are supported.
func parse(data []byte) ([]any, []any) {
	var signed, visible []any
	var block obj
	var input, thinking, sig, text bytes.Buffer
	started, tool := false, false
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
			return nil, nil
		}
		switch e.Type {
		case "message_start":
			if started {
				return nil, nil
			}
			started = true
		case "content_block_start":
			if !started || tool || block != nil || e.Block == nil || e.Index != len(signed)+len(visible) {
				return nil, nil
			}
			block = e.Block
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
			if block == nil || e.Index != len(signed)+len(visible) {
				return nil, nil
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
				return nil, nil
			}
		case "content_block_stop":
			if block == nil || e.Index != len(signed)+len(visible) {
				return nil, nil
			}
			switch block["type"] {
			case "thinking":
				if sig.Len() == 0 || len(visible) > 0 {
					return nil, nil
				}
				block["thinking"] = thinking.String()
				block["signature"] = sig.String()
				signed = append(signed, block)
			case "text":
				if text.Len() > 0 {
					visible = append(visible, obj{"type": "text", "text": text.String()})
				}
			case "tool_use":
				id, _ := block["id"].(string)
				name, _ := block["name"].(string)
				args, _ := block["input"].(obj)
				if id == "" || name == "" || (input.Len() > 0 && !decode(input.Bytes(), &args)) || args == nil {
					return nil, nil
				}
				visible = append(visible, obj{"type": "tool_use", "id": id, "name": name, "input": args})
				tool = true
			default:
				return nil, nil
			}
			block = nil
		case "message_stop":
			if tool && block == nil {
				return signed, visible
			}
			return nil, nil
		case "ping", "message_delta":
		default:
			return nil, nil
		}
	}
	return nil, nil
}
