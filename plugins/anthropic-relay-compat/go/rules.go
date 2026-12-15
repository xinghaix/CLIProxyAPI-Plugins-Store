package main

import (
	"fmt"
	"gopkg.in/yaml.v3"
	"regexp"
	"strings"
)

type rule struct {
	Indexes []string `yaml:"auth-indexes"`
	Models  []string `yaml:"models"`
}

type ruleSet map[string][]*regexp.Regexp

type config struct {
	Diagnostics bool   `yaml:"diagnostics"`
	Index       string `yaml:"auth-index"`
	Model       string `yaml:"model"`
	Rules       []rule `yaml:"rules"`
}

func (cfg *config) parseRules(raw []byte) (ruleSet, error) {
	if yaml.Unmarshal(raw, cfg) != nil {
		return nil, fmt.Errorf("invalid relay config")
	}
	legacy := cfg.Index != "" || cfg.Model != ""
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
