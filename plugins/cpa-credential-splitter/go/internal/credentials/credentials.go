package credentials

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

type Record struct {
	Index int
	Name  string
	Data  map[string]any
}

// ExtractJSON finds top-level JSON objects or arrays inside arbitrary text.
// Arrays containing objects are flattened into individual import records.
func ExtractJSON(input string) ([]Record, error) {
	if strings.TrimSpace(input) == "" {
		return nil, errors.New("input is empty")
	}

	var records []Record
	for offset := 0; offset < len(input); {
		start := nextJSONStart(input, offset)
		if start < 0 {
			break
		}
		end, err := balancedJSONEnd(input, start)
		if err != nil {
			return nil, fmt.Errorf("JSON near offset %d: %w", start, err)
		}
		value, err := decodeValue(input[start:end])
		if err != nil {
			offset = start + 1
			continue
		}
		objects, err := objectValues(value)
		if err != nil {
			return nil, fmt.Errorf("JSON near offset %d: %w", start, err)
		}
		for _, object := range objects {
			records = append(records, Record{Index: len(records) + 1, Name: fmt.Sprintf("credential-%03d.json", len(records)+1), Data: object})
		}
		offset = end
	}
	if len(records) == 0 {
		return nil, errors.New("no JSON object or object array found")
	}
	return records, nil
}

// ParseSections is retained for callers of the first version of the plugin.
func ParseSections(input string) ([]Record, error) { return ExtractJSON(input) }

func nextJSONStart(input string, offset int) int {
	for i := offset; i < len(input); i++ {
		if input[i] == '{' || input[i] == '[' {
			return i
		}
	}
	return -1
}

func balancedJSONEnd(input string, start int) (int, error) {
	stack := make([]byte, 0, 4)
	inString, escaped := false, false
	for i := start; i < len(input); i++ {
		ch := input[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{', '[':
			stack = append(stack, ch)
		case '}', ']':
			if len(stack) == 0 || !matching(stack[len(stack)-1], ch) {
				return 0, errors.New("unbalanced JSON delimiters")
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return i + 1, nil
			}
		}
	}
	return 0, errors.New("incomplete JSON value")
}

func matching(open, close byte) bool {
	return (open == '{' && close == '}') || (open == '[' && close == ']')
}

func decodeValue(raw string) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("multiple JSON values")
		}
		return nil, fmt.Errorf("invalid trailing JSON: %w", err)
	}
	return value, nil
}

func objectValues(value any) ([]map[string]any, error) {
	switch typed := value.(type) {
	case map[string]any:
		return []map[string]any{typed}, nil
	case []any:
		objects := make([]map[string]any, 0, len(typed))
		for index, item := range typed {
			object, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("array item %d is not a JSON object", index+1)
			}
			objects = append(objects, object)
		}
		if len(objects) == 0 {
			return nil, errors.New("JSON array is empty")
		}
		return objects, nil
	default:
		return nil, errors.New("JSON value must be an object or an array of objects")
	}
}

var secretKeys = map[string]struct{}{
	"access_token": {}, "refresh_token": {}, "id_token": {}, "token": {},
	"api_key": {}, "apikey": {}, "authorization": {}, "cookie": {},
	"client_secret": {}, "password": {}, "secret": {},
}

func Redact(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			normalized := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(key), "-", "_"))
			if _, ok := secretKeys[normalized]; ok || strings.HasSuffix(normalized, "_token") {
				out[key] = "[REDACTED]"
				continue
			}
			out[key] = Redact(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = Redact(item)
		}
		return out
	case string:
		if looksLikeBearerOrJWT(typed) {
			return "[REDACTED]"
		}
		return typed
	default:
		return value
	}
}

func looksLikeBearerOrJWT(value string) bool {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(strings.ToLower(trimmed), "bearer ") {
		return true
	}
	if strings.HasPrefix(trimmed, "eyJ") && strings.Count(trimmed, ".") >= 2 {
		return true
	}
	return strings.HasPrefix(trimmed, "rt.") && len(trimmed) > 12
}

func Marshal(record Record) ([]byte, error) { return json.MarshalIndent(record.Data, "", "  ") }
func MarshalRedacted(record Record) ([]byte, error) {
	return json.MarshalIndent(Redact(record.Data), "", "  ")
}

func Summary(records []Record) []map[string]any {
	out := make([]map[string]any, 0, len(records))
	for _, record := range records {
		keys := make([]string, 0, len(record.Data))
		for key := range record.Data {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out = append(out, map[string]any{"index": record.Index, "name": record.Name, "keys": keys})
	}
	return out
}

func IsJSON(value []byte) bool { return json.Valid(bytes.TrimSpace(value)) }
