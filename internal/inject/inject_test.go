package inject

import "testing"

func TestRuleSetAddTakeAndClear(t *testing.T) {
	var rs RuleSet

	r, err := rs.Add(map[string]any{
		"operation": "command",
		"when":      map[string]any{"location_id": "LOC-1"},
		"do":        map[string]any{"command_result": "REJECTED"},
		"times":     1,
	}, map[string]bool{"command": true})
	if err != nil {
		t.Fatalf("Add failed: %v", err)
	}
	if r.ID != "r1" || len(rs.List()) != 1 {
		t.Fatalf("unexpected rule add: %+v, list=%d", r, len(rs.List()))
	}

	if got := rs.Take(map[string]bool{"command": true}, map[string]any{"location_id": "LOC-2"}, nil); got != nil {
		t.Fatalf("expected nil match for wrong location, got %+v", got)
	}

	got := rs.Take(map[string]bool{"command": true}, map[string]any{"location_id": "LOC-1"}, nil)
	if got == nil || got.Do["command_result"] != "REJECTED" {
		t.Fatalf("expected match, got %+v", got)
	}
	if second := rs.Take(map[string]bool{"command": true}, map[string]any{"location_id": "LOC-1"}, nil); second != nil {
		t.Fatalf("expected rule to be exhausted after 1 hit, got %+v", second)
	}

	rs.Clear()
	if len(rs.List()) != 0 {
		t.Fatalf("expected empty list after Clear, got %d", len(rs.List()))
	}
}

func TestRuleSetValidationRejectsBadInput(t *testing.T) {
	var rs RuleSet
	if _, err := rs.Add(map[string]any{"operation": "nope", "do": map[string]any{"http_status": 500}}, map[string]bool{"command": true}); err == nil {
		t.Fatalf("expected error for unknown operation")
	}
	if _, err := rs.Add(map[string]any{"operation": "*", "do": map[string]any{"foo": "bar"}}, nil); err == nil {
		t.Fatalf("expected error for unknown action key")
	}
	if _, err := rs.Add(map[string]any{"unknown": 1, "do": map[string]any{"http_status": 500}}, nil); err == nil {
		t.Fatalf("expected error for unknown rule key")
	}
	if _, err := rs.Add(map[string]any{"do": map[string]any{"message": "no-primary"}}, nil); err == nil {
		t.Fatalf("expected error for missing primary action")
	}
	if _, err := rs.Add(map[string]any{"do": map[string]any{"http_status": 500, "status_code": "700"}}, nil); err == nil {
		t.Fatalf("expected error for conflicting status actions")
	}
	if _, err := rs.Add(map[string]any{"do": map[string]any{"http_status": 500}, "times": 0}, nil); err == nil {
		t.Fatalf("expected error for non-positive times")
	}
}

func TestRuleSetRemoveAndDig(t *testing.T) {
	var rs RuleSet
	r, err := rs.Add(map[string]any{
		"operation": "*",
		"when":      map[string]any{"nested.id": 42, "path.param": "p1"},
		"do":        map[string]any{"http_status": float64(503)},
	}, nil)
	if err != nil {
		t.Fatalf("Add failed: %v", err)
	}
	if got := rs.Take(map[string]bool{"any": true}, map[string]any{"nested": map[string]any{"id": 42}}, map[string]string{"param": "p1"}); got == nil {
		t.Fatal("expected match with nested body and pathParam")
	}
	if !rs.Remove(r.ID) || rs.Remove("nonexistent") {
		t.Fatal("unexpected Remove results")
	}
	if v, ok := Dig(map[string]any{"a": map[string]any{"b": "c"}}, "a.b"); !ok || v != "c" {
		t.Fatalf("Dig failed: %v %v", v, ok)
	}
	if _, ok := Dig(map[string]any{"a": "scalar"}, "a.b"); ok {
		t.Fatal("expected Dig on scalar to fail")
	}
}
