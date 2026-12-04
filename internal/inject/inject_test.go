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
}

func TestRuleSetRemoveAndDig(t *testing.T) {
	var rs RuleSet
	r, err := rs.Add(map[string]any{
		"operation": "*",
		"when":      map[string]any{"nested.items.0": float64(42)},
		"do":        map[string]any{"http_status": 503},
	}, nil)
	if err != nil {
		t.Fatalf("Add failed: %v", err)
	}
	body := map[string]any{"nested": map[string]any{"items": []any{int64(42), "x"}}}
	if got := rs.Take(map[string]bool{"any": true}, body, nil); got == nil || got.ID != r.ID {
		t.Fatalf("expected nested float64/int64 match, got %+v", got)
	}
	if !rs.Remove(r.ID) || rs.Remove("missing") {
		t.Fatalf("unexpected Remove result")
	}
	if _, ok := Dig(body, "nested.items.bad"); ok {
		t.Fatalf("expected Dig failure on non-numeric slice index")
	}
	if _, ok := Dig(body, "nested.missing"); ok {
		t.Fatalf("expected Dig failure on missing key")
	}
	if _, ok := Dig("scalar", "a"); ok {
		t.Fatalf("expected Dig failure on scalar")
	}
}
