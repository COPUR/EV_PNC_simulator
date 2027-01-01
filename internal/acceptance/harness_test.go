package acceptance

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPLT36GherkinFeatureAndRatchetExecuteEndToEnd(t *testing.T) {
	featurePath := filepath.Join("..", "..", "features", "plt", "45_e2e_acceptance_test_harness.feature")
	ratchetPath := filepath.Join("..", "..", "features", "acceptance-ratchet.json")

	spec, err := ParseFeatureFile(featurePath)
	if err != nil {
		t.Fatalf("ParseFeatureFile: %v", err)
	}
	if len(spec.Scenarios) != 4 {
		t.Fatalf("expected 4 PO-readable scenarios, got %d", len(spec.Scenarios))
	}

	lock, err := LoadRatchet(ratchetPath)
	if err != nil {
		t.Fatalf("LoadRatchet: %v", err)
	}
	if lock.WorkflowID != WorkflowIDPattern {
		t.Fatalf("unexpected workflow_id: %s", lock.WorkflowID)
	}

	reg := DefaultStepRegistry()
	first := RunFeature(spec, reg)
	second := RunFeature(spec, reg)

	if first.Failed != 0 || first.Passed != 4 {
		t.Fatalf("expected 4 passed / 0 failed, got %+v", first)
	}
	if second.Failed != 0 || second.Passed != first.Passed || len(second.Results) != len(first.Results) {
		t.Fatalf("expected idempotent re-run, first=%+v second=%+v", first, second)
	}
	if err := VerifyRatchet(lock, first); err != nil {
		t.Fatalf("VerifyRatchet failed on passing suite: %v", err)
	}
	md := first.RenderMarkdown()
	for _, want := range []string{"ACC-01", "ACC-02", "ACC-03", "ACC-04", "PASSED"} {
		if !strings.Contains(md, want) {
			t.Fatalf("rendered summary missing %q:\n%s", want, md)
		}
	}
}

func TestAcceptanceHarnessFailsClosedOnRegressionsUnmappedStepsAndInvalidSpecs(t *testing.T) {
	// 1. Regression ratchet rejects failed locked scenario
	lock := RatchetLock{
		WorkflowID:             WorkflowIDPattern,
		FeatureFile:            "features/plt/45_e2e_acceptance_test_harness.feature",
		LockedPassingScenarios: []string{"ACC-01", "ACC-02"},
	}
	regressed := SuiteReport{
		WorkflowID: WorkflowIDPattern,
		Passed:     1,
		Failed:     1,
		Results: []ScenarioRun{
			{ID: "ACC-01", Name: "Happy", Status: "passed"},
			{ID: "ACC-02", Name: "Rejected", Status: "failed", Error: "command mismatch"},
		},
	}
	if err := VerifyRatchet(lock, regressed); err == nil || !strings.Contains(err.Error(), "REGRESSION_LOCKED_SCENARIO_FAILED") {
		t.Fatalf("expected REGRESSION_LOCKED_SCENARIO_FAILED, got %v", err)
	}

	// 2. Regression ratchet rejects deleted/skipped locked scenario
	missingLocked := SuiteReport{
		WorkflowID: WorkflowIDPattern,
		Passed:     1,
		Failed:     0,
		Results: []ScenarioRun{
			{ID: "ACC-01", Name: "Happy", Status: "passed"},
		},
	}
	if err := VerifyRatchet(lock, missingLocked); err == nil || !strings.Contains(err.Error(), "REGRESSION_MISSING_LOCKED_SCENARIO") {
		t.Fatalf("expected REGRESSION_MISSING_LOCKED_SCENARIO, got %v", err)
	}

	// 3. Unmapped Gherkin step fails closed
	unmappedFeature := `
Feature: Unmapped step check
  @ACC-99
  Scenario: Unknown step fails closed
    Given a fresh OCPI 2.2.1 CPO simulator
    When an unimplemented magic step happens
`
	spec, err := ParseFeature(unmappedFeature)
	if err != nil {
		t.Fatalf("ParseFeature unmappedFeature: %v", err)
	}
	rep := RunFeature(spec, DefaultStepRegistry())
	if rep.Failed != 1 || !strings.Contains(rep.Results[0].Error, "UNMAPPED_STEP") {
		t.Fatalf("expected UNMAPPED_STEP failure, got %+v", rep)
	}
	if err := VerifyRatchet(RatchetLock{WorkflowID: WorkflowIDPattern}, rep); err == nil {
		t.Fatalf("expected VerifyRatchet to fail when any scenario failed")
	}

	// 4. Boilerplate Gherkin, missing Feature header, empty scenarios, or duplicate IDs fail closed
	badSpecs := []string{
		"Scenario: Missing feature header\n  Given something\n",
		"Feature: Empty feature\n",
		"Feature: Boilerplate\n  @ACC-10\n  Scenario: Bad\n    When the change is implemented as described\n",
		"Feature: Duplicate IDs\n  @ACC-10\n  Scenario: One\n    Given a fresh OCPI 2.2.1 CPO simulator\n  @ACC-10\n  Scenario: Two\n    Given a fresh OCPI 2.2.1 CPO simulator\n",
	}
	for _, raw := range badSpecs {
		if _, err := ParseFeature(raw); err == nil {
			t.Fatalf("expected ParseFeature error for %q", raw)
		}
	}

	// 5. Missing ratchet file fails closed
	if _, err := LoadRatchet(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatalf("expected error for missing ratchet file")
	}
	if _, err := ParseFeatureFile(filepath.Join(t.TempDir(), "missing.feature")); err == nil {
		t.Fatalf("expected error for missing feature file")
	}
}
