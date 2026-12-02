// Package inject implements fault-injection rule matching (`when` / `do` / `times`).
package inject

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
)

var (
	actionKeys = map[string]bool{
		"status_code": true, "http_status": true, "rate_limit": true, "delay_ms": true,
		"description": true, "additional_info": true, "body": true, "headers": true,
		"ocpi_status": true, "command_result": true, "message": true,
	}
	primaryKeys = map[string]bool{
		"status_code": true, "http_status": true, "rate_limit": true,
		"delay_ms": true, "ocpi_status": true, "command_result": true,
	}
)

// Rule defines one active failure-injection policy.
type Rule struct {
	ID        string         `json:"id"`
	Operation string         `json:"operation"`
	When      map[string]any `json:"when"`
	Do        map[string]any `json:"do"`
	Times     *int           `json:"times"`
	Hits      int            `json:"hits"`
}

// RuleSet stores ordered rules with thread-safe matching and hit accounting.
type RuleSet struct {
	mu    sync.Mutex
	seq   int
	rules []*Rule
}

// Add validates and appends a failure injection rule.
func (rs *RuleSet) Add(spec map[string]any, knownOps map[string]bool) (*Rule, error) {
	for k := range spec {
		if k != "operation" && k != "when" && k != "do" && k != "times" {
			return nil, fmt.Errorf("unknown rule key %q", k)
		}
	}
	op := "*"
	if rawOp, ok := spec["operation"].(string); ok && rawOp != "" {
		op = rawOp
	}
	if op != "*" && !knownOps[op] {
		return nil, fmt.Errorf("unknown operation %q", op)
	}
	doMap, ok := spec["do"].(map[string]any)
	if !ok || len(doMap) == 0 {
		return nil, fmt.Errorf("`do` must be a non-empty object")
	}
	hasPrimary := false
	statusKindCount := 0
	for k := range doMap {
		if !actionKeys[k] {
			return nil, fmt.Errorf("unknown action key %q", k)
		}
		if primaryKeys[k] {
			hasPrimary = true
		}
		if k == "status_code" || k == "http_status" || k == "ocpi_status" {
			statusKindCount++
		}
	}
	if !hasPrimary {
		return nil, fmt.Errorf("`do` needs at least one primary action")
	}
	if statusKindCount > 1 {
		return nil, fmt.Errorf("use only one of status_code, http_status, ocpi_status")
	}

	var times *int
	if tv, exists := spec["times"]; exists && tv != nil {
		num, ok := toInt(tv)
		if !ok || num < 1 {
			return nil, fmt.Errorf("`times` must be a positive integer")
		}
		times = &num
	}
	whenMap := map[string]any{}
	if wm, ok := spec["when"].(map[string]any); ok {
		for k, v := range wm {
			whenMap[k] = v
		}
	}
	clonedDo := map[string]any{}
	for k, v := range doMap {
		clonedDo[k] = v
	}

	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.seq++
	r := &Rule{
		ID:        fmt.Sprintf("r%d", rs.seq),
		Operation: op,
		When:      whenMap,
		Do:        clonedDo,
		Times:     times,
	}
	rs.rules = append(rs.rules, r)
	return copyRule(r), nil
}

// Take returns the first matching rule with remaining hits and increments its hit count.
func (rs *RuleSet) Take(keys map[string]bool, body any, pathParams map[string]string) *Rule {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	for _, r := range rs.rules {
		if r.Times != nil && r.Hits >= *r.Times {
			continue
		}
		if r.Operation != "*" && !keys[r.Operation] {
			continue
		}
		matched := true
		for path, want := range r.When {
			if strings.HasPrefix(path, "path.") {
				if pathParams == nil || pathParams[path[5:]] != fmt.Sprint(want) {
					matched = false
					break
				}
				continue
			}
			got, ok := Dig(body, path)
			if !ok || !valuesEqual(got, want) {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		r.Hits++
		return copyRule(r)
	}
	return nil
}

// List returns a snapshot of registered rules.
func (rs *RuleSet) List() []Rule {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	out := make([]Rule, len(rs.rules))
	for i, r := range rs.rules {
		out[i] = *copyRule(r)
	}
	return out
}

// Remove deletes a rule by ID.
func (rs *RuleSet) Remove(id string) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	for i, r := range rs.rules {
		if r.ID == id {
			rs.rules = append(rs.rules[:i], rs.rules[i+1:]...)
			return true
		}
	}
	return false
}

// Clear removes all rules.
func (rs *RuleSet) Clear() {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.rules = nil
}

// Dig traverses nested map/slice fields using dotted path notation.
func Dig(body any, dotted string) (any, bool) {
	cur := body
	for _, part := range strings.Split(dotted, ".") {
		switch m := cur.(type) {
		case map[string]any:
			next, ok := m[part]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(m) {
				return nil, false
			}
			cur = m[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

func copyRule(r *Rule) *Rule {
	c := *r
	return &c
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if x == float64(int(x)) {
			return int(x), true
		}
	}
	return 0, false
}

func valuesEqual(a, b any) bool {
	if ai, okA := toInt(a); okA {
		if bi, okB := toInt(b); okB {
			return ai == bi
		}
	}
	return reflect.DeepEqual(a, b)
}
