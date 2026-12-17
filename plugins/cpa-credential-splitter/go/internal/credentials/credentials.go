package credentials

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	MaxTextBytes = 2 << 20
	MaxRecords   = 200
	maxDepth     = 128
)

var (
	ErrTooLarge    = errors.New("文本超过 2 MiB / Text exceeds 2 MiB")
	ErrTooMany     = errors.New("每批最多 200 个 JSON 对象 / Maximum 200 JSON objects per batch")
	errTooDeep     = errors.New("JSON 嵌套过深 / JSON nesting exceeds 128 levels")
	provider       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	unsafeFilename = regexp.MustCompile(`[^a-zA-Z0-9@_+.-]+`)
)

type Record struct {
	Index int
	Data  map[string]json.RawMessage
}

func (r Record) field(key string) string {
	var value string
	if json.Unmarshal(r.Data[key], &value) != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func (r Record) Provider() string {
	t := r.field("type")
	if !provider.MatchString(t) || strings.EqualFold(t, "unknown") {
		return ""
	}
	return t
}

func (r Record) email() string {
	address := r.field("email")
	if len(address) > 254 || strings.Count(address, "@") != 1 || strings.ContainsAny(address, " \r\n\t") {
		return ""
	}
	return address
}

func (r Record) Filename() string {
	id := strings.ToLower(rand.Text()[:12])
	email := strings.Trim(unsafeFilename.ReplaceAllString(r.email(), "-"), ".-")
	if email != "" {
		return fmt.Sprintf("%s-%.96s-%s.json", r.Provider(), email, id)
	}
	return fmt.Sprintf("%s-%s-%03d.json", r.Provider(), id, r.Index)
}

// Index complete objects once, including children of broken log fragments.
// Arrays are transparent. A valid object owns its entire subtree.
func objectEnds(text string) ([]int32, error) {
	ends := make([]int32, len(text))
	var stack []int
	quoted, escaped := false, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quoted {
			switch {
			case c == '\r' || c == '\n':
				quoted, escaped = false, false // raw newlines cannot occur in JSON strings
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				quoted = false
			}
			continue
		}
		switch c {
		case '"':
			quoted = len(stack) > 0
		case '{', '[':
			if len(stack) >= maxDepth {
				return nil, errTooDeep
			}
			stack = append(stack, i)
		case '}', ']':
			if len(stack) == 0 {
				continue
			}
			start := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if text[start] == '{' && c == '}' {
				ends[start] = int32(i + 1)
			}
		}
	}
	return ends, nil
}

func ExtractJSON(input string) ([]Record, error) {
	if len(input) > MaxTextBytes {
		return nil, ErrTooLarge
	}
	if strings.TrimSpace(input) == "" {
		return nil, errors.New("请粘贴内容 / Paste content first")
	}
	ends, err := objectEnds(input)
	if err != nil {
		return nil, err
	}
	var records []Record
	// Bound the total work when multiple invalid wrappers share a large subtree.
	budget := 4 * MaxTextBytes
	for start := 0; start < len(input); start++ {
		end := int(ends[start])
		if end == 0 {
			continue
		}
		budget -= end - start
		if budget < 0 {
			return nil, errors.New("无效嵌套过多 / Too many malformed nested objects")
		}
		var data map[string]json.RawMessage
		if json.Unmarshal([]byte(input[start:end]), &data) != nil {
			continue
		}
		if len(records) >= MaxRecords {
			return nil, ErrTooMany
		}
		records = append(records, Record{Index: len(records) + 1, Data: data})
		start = end - 1
	}
	if len(records) == 0 {
		return nil, errors.New("未找到 JSON 对象 / No JSON objects found")
	}
	return records, nil
}

type Summary struct {
	Index int      `json:"index"`
	Type  string   `json:"type"`
	Email string   `json:"email,omitempty"`
	Keys  []string `json:"keys"`
}

func (r Record) Summary() Summary {
	keys := make([]string, 0, len(r.Data))
	for key := range r.Data {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return Summary{Index: r.Index, Type: r.Provider(), Email: r.email(), Keys: keys}
}
