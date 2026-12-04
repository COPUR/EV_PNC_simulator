package schema

import (
	"testing"
)

func TestResolveAndInlineWithEscapesAndCycles(t *testing.T) {
	doc := map[string]any{
		"components": map[string]any{
			"schemas": map[string]any{
				"a/b~c": map[string]any{"type": "string"},
				"Node": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"self": map[string]any{"$ref": "#/components/schemas/Node"},
						"leaf": map[string]any{"$ref": "#/components/schemas/a~1b~0c"},
					},
				},
			},
		},
	}

	resolved := Resolve(doc, map[string]any{"$ref": "#/components/schemas/a~1b~0c"})
	if rm, ok := resolved.(map[string]any); !ok || rm["type"] != "string" {
		t.Fatalf("Resolve escaped ref failed: %#v", resolved)
	}

	if rm, ok := Resolve(doc, map[string]any{"$ref": "external.yaml#/Foo"}).(map[string]any); !ok || len(rm) != 0 {
		t.Fatalf("expected empty map for external ref, got %#v", rm)
	}

	inlined := Inline(doc, map[string]any{"$ref": "#/components/schemas/Node"}, nil).(map[string]any)
	props := inlined["properties"].(map[string]any)
	if leaf := props["leaf"].(map[string]any); leaf["type"] != "string" {
		t.Fatalf("expected leaf inlined, got %#v", leaf)
	}
	if self := props["self"].(map[string]any); len(self) != 0 {
		t.Fatalf("expected cyclic self ref cut off, got %#v", self)
	}
}

func TestSampleAndValidateSchemas(t *testing.T) {
	doc := map[string]any{
		"components": map[string]any{
			"schemas": map[string]any{
				"Base": map[string]any{
					"type":     "object",
					"required": []any{"id", "count", "ratio", "active", "ts", "status", "tags"},
					"properties": map[string]any{
						"id":     map[string]any{"type": "string", "format": "uuid"},
						"count":  map[string]any{"type": "integer"},
						"ratio":  map[string]any{"type": "number"},
						"active": map[string]any{"type": "boolean"},
						"ts":     map[string]any{"type": "string", "format": "date-time"},
						"status": map[string]any{"type": "string", "pattern": "^(Available|Occupied)$"},
						"tags":   map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "string", "enum": []any{"fast"}}},
					},
				},
			},
		},
	}

	allOfSchema := map[string]any{
		"allOf": []any{
			map[string]any{"$ref": "#/components/schemas/Base"},
			map[string]any{
				"type":     "object",
				"required": []any{"choice"},
				"properties": map[string]any{
					"choice": map[string]any{
						"oneOf": []any{
							map[string]any{"type": "object", "properties": map[string]any{"other": map[string]any{"type": "string"}}, "required": []any{"other"}},
							map[string]any{"type": "object", "properties": map[string]any{"preferred": map[string]any{"type": "string", "example": "picked"}}, "required": []any{"preferred"}},
						},
					},
				},
			},
		},
	}

	sample := Sample(doc, allOfSchema, 0, "preferred").(map[string]any)
	if sample["count"] != 1 || sample["ratio"] != 1.0 || sample["active"] != true || sample["status"] != "Available" {
		t.Fatalf("unexpected sample primitives: %#v", sample)
	}
	if tags := sample["tags"].([]any); len(tags) != 1 || tags[0] != "fast" {
		t.Fatalf("unexpected array sample: %#v", tags)
	}
	if choice := sample["choice"].(map[string]any); choice["preferred"] != "picked" {
		t.Fatalf("expected preferred oneOf branch, got %#v", choice)
	}

	if errs := Validate(doc, map[string]any{"$ref": "#/components/schemas/Base"}, sample, nil); len(errs) != 0 {
		t.Fatalf("expected valid sample, got errs=%v", errs)
	}
	if errs := Validate(doc, map[string]any{"$ref": "#/components/schemas/Base"}, "not-an-object", nil); len(errs) != 1 {
		t.Fatalf("expected object type error, got %v", errs)
	}
	errs := Validate(doc, map[string]any{"$ref": "#/components/schemas/Base"}, map[string]any{"id": "1"}, map[string]bool{"count": true})
	if len(errs) == 0 {
		t.Fatal("expected missing required properties errors")
	}
	if errs := Validate(doc, map[string]any{"oneOf": []any{}}, sample, nil); errs != nil {
		t.Fatalf("expected nil for oneOf top-level validation, got %v", errs)
	}
	if empty := Sample(doc, map[string]any{"type": "object"}, 9, ""); len(empty.(map[string]any)) != 0 {
		t.Fatalf("expected depth cutoff empty map, got %v", empty)
	}
	if arr := Inline(doc, []any{map[string]any{"$ref": "#/components/schemas/a~1b~0c"}}, nil).([]any); len(arr) != 1 {
		t.Fatalf("expected slice inlined, got %v", arr)
	}
}
