package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	fallbackModeAuto   = "auto"
	fallbackModeStrict = "strict"
	fallbackModeOff    = "off"
)

type rule struct {
	Indexes []string `yaml:"auth-indexes" json:"auth-indexes"`
	Models  []string `yaml:"models" json:"models"`
}

type ruleSet map[string][]*regexp.Regexp

// yaml.v3 otherwise silently truncates fractional numbers into integers.
type kib int

func (k *kib) UnmarshalYAML(n *yaml.Node) error {
	if n.ShortTag() != "!!int" {
		return fmt.Errorf("expected integer KiB")
	}
	return n.Decode((*int)(k))
}

type limits struct {
	Timeout time.Duration `yaml:"capture-timeout"`
	TTL     time.Duration `yaml:"cache-ttl"`
	KiB     kib           `yaml:"max-response-kib"`
}

func defaultLimits() limits {
	return limits{Timeout: 15 * time.Minute, TTL: 30 * time.Minute, KiB: 2048}
}

type config struct {
	Limits                limits `yaml:",inline"`
	Diagnostics           bool   `yaml:"diagnostics"`
	CrossProtocolFallback string `yaml:"cross-protocol-fallback"`
	Index                 string `yaml:"auth-index"`
	Model                 string `yaml:"model"`
	Rules                 []rule `yaml:"rules"`
	legacy                bool
}

func normalizeFallbackMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		return fallbackModeAuto, nil
	}
	switch mode {
	case fallbackModeAuto, fallbackModeStrict, fallbackModeOff:
		return mode, nil
	default:
		return "", fmt.Errorf("cross-protocol-fallback must be auto, strict, or off")
	}
}

func (cfg *config) parseRules(raw []byte) (ruleSet, error) {
	cfg.Limits = defaultLimits()
	cfg.CrossProtocolFallback = fallbackModeAuto
	if yaml.Unmarshal(raw, cfg) != nil {
		return nil, fmt.Errorf("invalid relay config")
	}
	mode, err := normalizeFallbackMode(cfg.CrossProtocolFallback)
	if err != nil {
		return nil, err
	}
	cfg.CrossProtocolFallback = mode

	l := cfg.Limits
	if l.Timeout < time.Second || l.Timeout > time.Hour || l.TTL < time.Second || l.TTL > 24*time.Hour || l.KiB < 1 || l.KiB > 4096 {
		return nil, fmt.Errorf("capture-timeout must be 1s..1h, cache-ttl 1s..24h, max-response-kib 1..4096")
	}
	legacy := cfg.Index != "" || cfg.Model != ""
	cfg.legacy = legacy
	if legacy {
		if len(cfg.Rules) > 0 {
			return nil, fmt.Errorf("use rules or legacy auth-index/model, not both")
		}
		cfg.Rules = []rule{{[]string{cfg.Index}, []string{cfg.Model}}}
	}
	out := ruleSet{}
	for i, r := range cfg.Rules {
		if len(r.Indexes) == 0 || len(r.Models) == 0 {
			return nil, fmt.Errorf("rule %d needs auth-indexes and models", i+1)
		}
		var patterns []*regexp.Regexp
		for _, m := range r.Models {
			if m == "" || strings.TrimSpace(m) != m {
				return nil, fmt.Errorf("invalid model in rule %d", i+1)
			}
			expr := regexp.QuoteMeta(m)
			// v0.1.0 treated even a literal star as an exact model name.
			if !legacy {
				expr = strings.ReplaceAll(expr, `\*`, `.*`)
			}
			re, err := regexp.Compile("^" + expr + "$")
			if err != nil {
				return nil, fmt.Errorf("invalid pattern in rule %d", i+1)
			}
			patterns = append(patterns, re)
		}
		for _, id := range r.Indexes {
			if id == "" || strings.TrimSpace(id) != id || strings.Contains(id, "*") {
				return nil, fmt.Errorf("expected exact auth-index in rule %d", i+1)
			}
			out[id] = append(out[id], patterns...)
		}
	}
	return out, nil
}

func (rules ruleSet) matches(id, model string) bool {
	if id == "" || strings.TrimSpace(model) == "" {
		return false
	}
	for _, re := range rules[id] {
		if re.MatchString(model) {
			return true
		}
	}
	return false
}

func configEqual(a, b config) bool {
	if a.Limits != b.Limits ||
		a.Diagnostics != b.Diagnostics ||
		a.CrossProtocolFallback != b.CrossProtocolFallback ||
		a.Index != b.Index ||
		a.Model != b.Model ||
		a.legacy != b.legacy ||
		len(a.Rules) != len(b.Rules) {
		return false
	}
	for i := range a.Rules {
		if !slices.Equal(a.Rules[i].Indexes, b.Rules[i].Indexes) || !slices.Equal(a.Rules[i].Models, b.Rules[i].Models) {
			return false
		}
	}
	return true
}

func ruleModels(cfg config) map[string][]string {
	out := make(map[string][]string, len(cfg.Rules))
	for _, r := range cfg.Rules {
		for _, id := range r.Indexes {
			out[id] = append(out[id], r.Models...)
		}
	}
	return out
}

// narrowedAuthIndexes returns every auth-index present in oldCfg whose model
// match set is not strictly preserved in newCfg (removed or modified rules).
func narrowedAuthIndexes(oldCfg, newCfg config) []string {
	oldMap := ruleModels(oldCfg)
	newMap := ruleModels(newCfg)
	var narrowed []string
	for id, oldModels := range oldMap {
		if oldCfg.legacy != newCfg.legacy {
			narrowed = append(narrowed, id)
			continue
		}
		newModels, ok := newMap[id]
		if !ok {
			narrowed = append(narrowed, id)
			continue
		}
		for _, m := range oldModels {
			if !slices.Contains(newModels, m) {
				narrowed = append(narrowed, id)
				break
			}
		}
	}
	return narrowed
}
