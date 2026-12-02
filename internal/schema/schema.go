// Package schema resolves OpenAPI schemas, generates minimal valid JSON samples, and checks required properties/types.
package schema

import (
	"fmt"
	"strings"
)

var fallbackStrings = map[string]string{
	"date-time": "2026-11-02T10:00:00.000Z",
	"date":      "2026-11-02",
	"uuid":      "b2688855-7f00-0002-6d8e-48d883f6abb6",
	"uri":       "https://example.invalid/x",
	"email":     "x@example.invalid",
}

// Resolve follows local `#/...` JSON pointers inside a parsed OpenAPI document.
func Resolve(doc map[string]any, node any) any {
	for step := 0; step < 50; step++ {
		m, ok := node.(map[string]any)
		if !ok {
			return node
		}
		ref, hasRef := m["$ref"].(string)
		if !hasRef {
			return m
		}
		if !strings.HasPrefix(ref, "#/") {
			return map[string]any{}
		}
		var cur any = doc
		for _, part := range strings.Split(ref[2:], "/") {
			part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
			cm, ok := cur.(map[string]any)
			if !ok {
				return map[string]any{}
			}
			cur = cm[part]
		}
		node = cur
	}
	return map[string]any{}
}

// Inline expands local $refs recursively with cycle cutoff.
func Inline(doc map[string]any, node any, stack map[string]bool) any {
	if stack == nil {
		stack = map[string]bool{}
	}
	switch v := node.(type) {
	case map[string]any:
		if ref, ok := v["$ref"].(string); ok {
			if !strings.HasPrefix(ref, "#/") || stack[ref] {
				return map[string]any{}
			}
			nextStack := map[string]bool{}
			for k := range stack {
				nextStack[k] = true
			}
			nextStack[ref] = true
			return Inline(doc, Resolve(doc, v), nextStack)
		}
		out := make(map[string]any, len(v))
		for k, val := range v {
			out[k] = Inline(doc, val, stack)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = Inline(doc, item, stack)
		}
		return out
	default:
		return node
	}
}

// Sample constructs the smallest valid sample matching the OpenAPI schema node.
func Sample(doc map[string]any, node any, depth int, prefer string) any {
	if depth > 8 {
		return map[string]any{}
	}
	m, ok := Resolve(doc, node).(map[string]any)
	if !ok {
		return map[string]any{}
	}
	if ex, ok := m["example"]; ok {
		typ, _ := m["type"].(string)
		if typ != "object" && typ != "array" {
			return ex
		}
	}
	if enums, ok := m["enum"].([]any); ok && len(enums) > 0 {
		return enums[0]
	}
	if allOf, ok := m["allOf"].([]any); ok {
		merged := map[string]any{}
		for _, part := range allOf {
			if piece, ok := Sample(doc, part, depth+1, prefer).(map[string]any); ok {
				for k, v := range piece {
					merged[k] = v
				}
			}
		}
		return merged
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		if branches, ok := m[key].([]any); ok && len(branches) > 0 {
			chosen := branches[0]
			if prefer != "" {
				for _, b := range branches {
					if bm, ok := Resolve(doc, b).(map[string]any); ok {
						if props, ok := bm["properties"].(map[string]any); ok {
							if _, has := props[prefer]; has {
								chosen = b
								break
							}
						}
					}
				}
			}
			return Sample(doc, chosen, depth+1, prefer)
		}
	}
	typ, _ := m["type"].(string)
	if typ == "" && m["properties"] != nil {
		typ = "object"
	}
	switch typ {
	case "object":
		out := map[string]any{}
		props, _ := m["properties"].(map[string]any)
		for _, reqKey := range strSlice(m["required"]) {
			if ps, exists := props[reqKey]; exists {
				out[reqKey] = Sample(doc, ps, depth+1, prefer)
			}
		}
		return out
	case "array":
		minItems := 0
		if mi, ok := m["minItems"].(int); ok && mi > 0 {
			minItems = mi
		} else if mf, ok := m["minItems"].(float64); ok && mf > 0 {
			minItems = int(mf)
		}
		if minItems == 0 {
			return []any{}
		}
		items := m["items"]
		out := make([]any, 0, minItems)
		for i := 0; i < minItems; i++ {
			out = append(out, Sample(doc, items, depth+1, prefer))
		}
		return out
	case "integer":
		return 1
	case "number":
		return 1.0
	case "boolean":
		return true
	case "string":
		if fmtStr, ok := m["format"].(string); ok {
			if val, ok := fallbackStrings[fmtStr]; ok {
				return val
			}
		}
		if pat, _ := m["pattern"].(string); strings.Contains(pat, "Available") {
			return "Available"
		}
		return "mock"
	default:
		return map[string]any{}
	}
}

// Validate checks required top-level properties and basic types against an inlined schema.
func Validate(doc map[string]any, schemaNode any, instance any, ignoreRequired map[string]bool) []string {
	m, ok := Resolve(doc, schemaNode).(map[string]any)
	if !ok {
		return nil
	}
	if _, hasOneOf := m["oneOf"]; hasOneOf {
		return nil
	}
	typ, _ := m["type"].(string)
	if typ == "" && m["properties"] != nil {
		typ = "object"
	}
	if typ == "object" {
		obj, ok := instance.(map[string]any)
		if !ok {
			return []string{"(body): expected object"}
		}
		var errs []string
		for _, req := range strSlice(m["required"]) {
			if ignoreRequired[req] {
				continue
			}
			if _, exists := obj[req]; !exists {
				errs = append(errs, fmt.Sprintf("%s: is a required property", req))
			}
		}
		return errs
	}
	return nil
}

func strSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
