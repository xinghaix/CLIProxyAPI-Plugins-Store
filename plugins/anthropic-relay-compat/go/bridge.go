package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// CPA 8.1.27 omits request IDs on both native translation hooks.
// Bind a 192-bit random ticket to the selected attempt so concurrent requests
// never share state, and keep token matching resilient to pre-translation edits.
// ponytail: global mutex + linear scan over <=16 active attempts; index by token if cap grows.
type translation struct {
	scope         digest
	token, source string
	normalized    bool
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
		if source == "gemini" {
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

// Cleanup must survive attempt expiry or a config reset between translation passes.
var ticketPrefix = "[arc:" + rand.Text() + ":"
var ticketPattern = regexp.MustCompile(regexp.QuoteMeta(ticketPrefix) + `[0-9a-f]{48}[dn]\]`)

func bridge(r pluginapi.RequestInterceptRequest, body obj, a *attempt, scope digest) []byte {
	for _, t := range candidateTools(body, r.SourceFormat) {
		desc, ok := t["description"].(string)
		// CPA omits null descriptions when translating to Claude.
		if (!ok && t["description"] != nil) || t["defer_loading"] == true {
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
		if err != nil || len(out) > 4<<20 {
			break
		}
		a.link = &translation{scope: scope, token: token, source: r.SourceFormat}
		trace(r.RequestID, "translation_pending")
		return out
	}
	delete(active, r.RequestID)
	trace(r.RequestID, "no_function_tool")
	return nil
}

func normalize(r pluginapi.RequestTransformRequest) []byte {
	if r.ToFormat != "claude" || r.FromFormat == "claude" {
		return nil
	}
	var body obj
	if !bytes.Contains(r.Body, []byte(ticketPrefix)) || !decode(r.Body, &body) {
		return nil
	}
	tools, _ := body["tools"].([]any)

	var token string
	for _, item := range tools {
		t, _ := item.(obj)
		desc, _ := t["description"].(string)
		if match := ticketPattern.FindString(desc); match != "" {
			token = match
			t["description"] = ticketPattern.ReplaceAllString(desc, "")
			if strings.HasSuffix(match, "n]") && t["description"] == "" {
				delete(t, "description")
			}
		}
	}
	if token == "" {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	for id, a := range active {
		l := a.link
		if l == nil || l.token != token || l.source != r.FromFormat {
			continue
		}
		clean, err := json.Marshal(body)
		if err != nil {
			return nil
		}
		if !time.Now().Before(a.expires) {
			trace(id, "capture_expired")
			delete(active, id)
			return clean
		}
		if len(clean) > 4<<20 {
			delete(active, id)
			return clean
		}
		l.normalized = true
		trace(id, "translated")
		if out := replay(id, body, a, l.scope); out != nil {
			return out
		}
		return clean
	}
	clean, _ := json.Marshal(body)
	return clean
}

func observe(r pluginapi.ResponseTransformRequest) {
	if r.FromFormat != "claude" || r.ToFormat == "claude" {
		return
	}
	mu.Lock()
	idle := len(active) == 0
	mu.Unlock()
	if idle || len(r.OriginalRequest) > 4<<20 {
		return
	}
	// CPA supplies no request ID here. Scan once outside the lock, not once per attempt.
	token := string(ticketPattern.Find(r.OriginalRequest))
	if token == "" {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	for id, a := range active {
		l := a.link
		if l == nil || !l.normalized || l.source != r.ToFormat || l.token != token {
			continue
		}
		b := r.Body
		if rejectCapture(id, a, len(b)) {
			return
		}
		// ClaudeExecutor streams upstream even for non-streaming translated clients
		// and passes the aggregated SSE payload into TranslateNonStream.
		if !r.Stream && !a.stream && !json.Valid(b) {
			a.stream = true
			captureLocked(id, a, append(bytes.Clone(b), '\n', '\n'), true)
			delete(active, id)
			return
		}
		if r.Stream {
			trimmed := bytes.TrimSpace(b)
			if !bytes.HasPrefix(trimmed, []byte("data:")) {
				return
			}
			b = append(bytes.Clone(trimmed), '\n', '\n')
		}
		captureLocked(id, a, b, r.Stream)
		if !r.Stream {
			delete(active, id)
		}
		return
	}
}
