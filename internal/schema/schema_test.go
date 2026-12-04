package schema

import (
	"reflect"
	"testing"
)

func TestResolveInlineSampleAndValidate(t *testing.T) {
	doc := map[string]any{
		"components": map[string]any{
			"schemas": map[string]any{
				"Status": map[string]any{
					"type": "string",
					"enum": []any{"ACTIVE", "STOPPED"},
				},
				"Item": map[string]any{
					"type":     "object",
					"required": []any{"id", "status", "created", "flag", "amount", "count", "tags"},
					"properties": map[string]any{
						"id":      map[string]any{"type": "string", "format": "uuid"},
						"status":  map[string]any{"$ref": "#/components/schemas/Status"},
						"created": map[string]any{"type": "string", "format": "date-time"},
						"flag":    map[string]any{"type": "boolean"},
						"amount":  map[string]any{"type": "number"},
						"count":   map[string]any{"type": "integer"},
						"tags":    map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "string", "pattern": "Available|Occupied"}},
					},
				},
				"Cycle": map[string]any{
					"$ref": "#/components/schemas/Cycle",
				},
			},
		},
	}

	resolved := Resolve(doc, map[string]any{"$ref": "#/components/schemas/Status"})
	if m, ok := resolved.(map[string]any); !ok || m["type"] != "string" {
		t.Fatalf("unexpected Resolve: %+v", resolved)
	}
	if ext := Resolve(doc, map[string]any{"$ref": "https://example.com/other.json"}); !reflect.DeepEqual(ext, map[string]any{}) {
		t.Fatalf("expected empty map for external ref, got %+v", ext)
	}
	if cyc := Inline(doc, map[string]any{"$ref": "#/components/schemas/Cycle"}, nil); !reflect.DeepEqual(cyc, map[string]any{}) {
		t.Fatalf("expected cycle cutoff empty map, got %+v", cyc)
	}

	inlined := Inline(doc, map[string]any{"$ref": "#/components/schemas/Item"}, nil)
	sample := Sample(doc, inlined, 0, "")
	obj, ok := sample.(map[string]any)
	if !ok {
		t.Fatalf("expected sample object, got %T", sample)
	}
	if obj["status"] != "ACTIVE" || obj["flag"] != true || obj["count"] != 1 {
		t.Fatalf("unexpected sample values: %+v", obj)
	}
	if errs := Validate(doc, inlined, obj, nil); len(errs) != 0 {
		t.Fatalf("expected valid sample, got errs=%v", errs)
	}

	if errs := Validate(doc, inlined, "not-an-obj", nil); len(errs) != 1 {
		t.Fatalf("expected object error, got %v", errs)
	}
	if errs := Validate(doc, inlined, map[string]any{"id": "1"}, map[string]bool{"status": true, "created": true, "flag": true, "amount": true, "count": true, "tags": true}); len(errs) != 0 {
		t.Fatalf("expected ignoreRequired to pass, got %v", errs)
	}
	if errs := Validate(doc, inlined, map[string]any{}, nil); len(errs) != 7 {
		t.Fatalf("expected 7 missing required errors, got %d (%v)", len(errs), errs)
	}

	// allOf + oneOf prefer branch
	combo := map[string]any{
		"allOf": []any{
			map[string]any{"type": "object", "required": []any{"a"}, "properties": map[string]any{"a": map[string]any{"type": "string", "example": "ex-a"}}},
		},
	}
	if got := Sample(doc, combo, 0, ""); !reflect.DeepEqual(got, map[string]any{"a": "ex-a"}) {
		t.Fatalf("unexpected allOf sample: %+v", got)
	}
	oneOfNode := map[string]any{
		"oneOf": []any{
			map[string]any{"type": "object", "required": []any{"alpha"}, "properties": map[string]any{"alpha": map[string]any{"type": "string"}}},
			map[string]any{"type": "object", "required": []any{"beta"}, "properties": map[string]any{"beta": map[string]any{"type": "string"}}},
		},
	}
	if got := Sample(doc, oneOfNode, 0, "beta"); !reflect.DeepEqual(got, map[string]any{"beta": "mock"}) {
		t.Fatalf("unexpected oneOf preferred sample: %+v", got)
	}
	if errs := Validate(doc, oneOfNode, map[string]any{}, nil); len(errs) != 0 {
		t.Fatalf("expected oneOf Validate bypass, got %v", errs)
	}
	if got := Sample(doc, map[string]any{"type": "string"}, 9, ""); !reflect.DeepEqual(got, map[string]any{}) {
		t.Fatalf("expected depth cutoff empty map, got %+v", got)
	}
}
