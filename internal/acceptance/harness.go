// Package acceptance implements a PO-readable Gherkin end-to-end acceptance test harness
// and monotonic regression ratchet ("a passing scenario never fails again") for EV_PNC_simulator.
//
// Trace: PLT-36 / UC-PLT-37 / PLT-FS-07 / PLT-F45
// WorkflowIdPattern: /plt/e2e-acceptance-harness/repo-ci-guardrails/mvp-1/po-readable-acceptance-suite/v01/run-acceptance-harness
package acceptance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/COPUR/EV_PNC_simulator/internal/cpo"
	"github.com/COPUR/EV_PNC_simulator/internal/iso15118"
	"github.com/COPUR/EV_PNC_simulator/internal/replay"
)

// WorkflowIDPattern is the canonical PLT-36 / UC-PLT-37 workflow trace identifier.
const WorkflowIDPattern = "/plt/e2e-acceptance-harness/repo-ci-guardrails/mvp-1/po-readable-acceptance-suite/v01/run-acceptance-harness"

var scenarioIDTagRe = regexp.MustCompile(`^@(ACC-[0-9]+)$`)

// StepLine represents a single parsed Gherkin step.
type StepLine struct {
	Keyword string `json:"keyword"`
	Text    string `json:"text"`
}

// ScenarioSpec represents one PO-readable Gherkin scenario.
type ScenarioSpec struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Tags  []string   `json:"tags"`
	Steps []StepLine `json:"steps"`
}

// FeatureSpec represents a parsed Gherkin feature document.
type FeatureSpec struct {
	Title     string         `json:"title"`
	Tags      []string       `json:"tags"`
	Scenarios []ScenarioSpec `json:"scenarios"`
}

// ScenarioRun records the outcome of executing one scenario.
type ScenarioRun struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Status        string `json:"status"` // "passed" | "failed"
	StepsExecuted int    `json:"steps_executed"`
	Error         string `json:"error,omitempty"`
}

// SuiteReport summarizes an end-to-end acceptance suite execution.
type SuiteReport struct {
	WorkflowID string        `json:"workflow_id"`
	Feature    string        `json:"feature"`
	Passed     int           `json:"passed"`
	Failed     int           `json:"failed"`
	Results    []ScenarioRun `json:"results"`
}

// RenderMarkdown renders a concise PO-readable Markdown table of scenario outcomes.
func (r SuiteReport) RenderMarkdown() string {
	var sb strings.Builder
	sb.WriteString("# E2E Acceptance Suite Report\n")
	sb.WriteString("- Workflow: " + r.WorkflowID + "\n")
	sb.WriteString(fmt.Sprintf("- Summary: %d passed, %d failed\n\n", r.Passed, r.Failed))
	sb.WriteString("| ID | Scenario | Status |\n| --- | --- | --- |\n")
	for _, res := range r.Results {
		sb.WriteString(fmt.Sprintf("| %s | %s | %s |\n", res.ID, res.Name, strings.ToUpper(res.Status)))
	}
	return sb.String()
}

// RatchetLock records passing scenario IDs that must never regress or disappear.
type RatchetLock struct {
	WorkflowID             string   `json:"workflow_id"`
	FeatureFile            string   `json:"feature_file"`
	LockedPassingScenarios []string `json:"locked_passing_scenarios"`
}

// ParseFeatureFile reads and validates a Gherkin .feature file from disk.
func ParseFeatureFile(path string) (FeatureSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return FeatureSpec{}, fmt.Errorf("read feature file %s: %w", path, err)
	}
	return ParseFeature(string(raw))
}

// ParseFeature parses PO-readable Gherkin text and rejects boilerplate or duplicate scenario IDs.
func ParseFeature(raw string) (FeatureSpec, error) {
	if strings.Contains(raw, "is implemented as described") || strings.Contains(raw, "handles that input") {
		return FeatureSpec{}, fmt.Errorf("boilerplate Gherkin phrases are forbidden in acceptance specs")
	}

	var spec FeatureSpec
	var pendingTags []string
	var cur *ScenarioSpec
	seenIDs := map[string]bool{}

	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "@") {
			pendingTags = append(pendingTags, strings.Fields(trimmed)...)
			continue
		}
		if strings.HasPrefix(trimmed, "Feature:") {
			spec.Title = strings.TrimSpace(strings.TrimPrefix(trimmed, "Feature:"))
			spec.Tags = append(spec.Tags, pendingTags...)
			pendingTags = nil
			continue
		}
		if strings.HasPrefix(trimmed, "Scenario:") {
			if spec.Title == "" {
				return FeatureSpec{}, fmt.Errorf("Scenario declared before Feature header")
			}
			if cur != nil {
				spec.Scenarios = append(spec.Scenarios, *cur)
			}
			name := strings.TrimSpace(strings.TrimPrefix(trimmed, "Scenario:"))
			id := ""
			for _, tag := range pendingTags {
				if m := scenarioIDTagRe.FindStringSubmatch(tag); m != nil {
					id = m[1]
					break
				}
			}
			if id == "" {
				id = fmt.Sprintf("SCN-%02d", len(spec.Scenarios)+1)
			}
			if seenIDs[id] {
				return FeatureSpec{}, fmt.Errorf("duplicate scenario ID %q", id)
			}
			seenIDs[id] = true
			cur = &ScenarioSpec{ID: id, Name: name, Tags: append([]string(nil), pendingTags...)}
			pendingTags = nil
			continue
		}
		if cur != nil {
			for _, kw := range []string{"Given ", "When ", "Then ", "And ", "But "} {
				if strings.HasPrefix(trimmed, kw) {
					cur.Steps = append(cur.Steps, StepLine{
						Keyword: strings.TrimSpace(kw),
						Text:    strings.TrimSpace(strings.TrimPrefix(trimmed, kw)),
					})
					break
				}
			}
		}
	}
	if cur != nil {
		spec.Scenarios = append(spec.Scenarios, *cur)
	}
	if spec.Title == "" {
		return FeatureSpec{}, fmt.Errorf("missing Feature: header")
	}
	if len(spec.Scenarios) == 0 {
		return FeatureSpec{}, fmt.Errorf("feature %q declares zero scenarios", spec.Title)
	}
	return spec, nil
}

// World holds isolated per-scenario runtime state for real simulator execution.
type World struct {
	CPOHandler      http.Handler
	CPOSim          *cpo.Simulator
	AuthHeader      string
	LastCmdResult   string
	ActiveSessionID string
	Vehicle         replay.VehicleProfile
	ContractCert    *iso15118.ContractCertificate
	CorridorReport  *replay.TripReplayReport
}

func (w *World) doJSON(method, path, auth string, body any) (int, map[string]any, error) {
	if w.CPOHandler == nil {
		return 0, nil, fmt.Errorf("CPO simulator not initialized")
	}
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return 0, nil, err
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	w.CPOHandler.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			return rec.Code, nil, fmt.Errorf("%s %s decode: %w", method, path, err)
		}
	}
	return rec.Code, out, nil
}

type stepDef struct {
	pattern *regexp.Regexp
	fn      func(w *World, match []string) error
}

// StepRegistry maps PO-readable Gherkin step patterns to executable simulator assertions.
type StepRegistry struct {
	defs []stepDef
}

// Register adds a regex step definition.
func (r *StepRegistry) Register(expr string, fn func(w *World, match []string) error) {
	r.defs = append(r.defs, stepDef{pattern: regexp.MustCompile(expr), fn: fn})
}

// Execute runs the first matching step definition or fails closed with UNMAPPED_STEP.
func (r *StepRegistry) Execute(w *World, step StepLine) error {
	for _, d := range r.defs {
		if m := d.pattern.FindStringSubmatch(step.Text); m != nil {
			return d.fn(w, m)
		}
	}
	return fmt.Errorf("UNMAPPED_STEP: %s %s", step.Keyword, step.Text)
}

// DefaultStepRegistry wires real executable step definitions to internal/cpo, internal/iso15118, and internal/replay.
func DefaultStepRegistry() *StepRegistry {
	reg := &StepRegistry{}

	reg.Register(`^a fresh OCPI 2\.2\.1 CPO simulator$`, func(w *World, _ []string) error {
		h, sim, _ := cpo.NewHandler("http://cpo.acceptance.local")
		w.CPOHandler = h
		w.CPOSim = sim
		return nil
	})

	reg.Register(`^the eMSP discovers OCPI version "([^"]+)" and registers credentials$`, func(w *World, m []string) error {
		code, ver, err := w.doJSON(http.MethodGet, "/ocpi/versions", "", nil)
		if err != nil || code != http.StatusOK {
			return fmt.Errorf("versions failed code=%d err=%v", code, err)
		}
		versions, _ := ver["data"].([]any)
		if len(versions) == 0 || versions[0].(map[string]any)["version"] != m[1] {
			return fmt.Errorf("expected version %q, got %v", m[1], versions)
		}
		code, cred, err := w.doJSON(http.MethodPost, "/ocpi/2.2.1/credentials", "Token CPO-TOKEN-A", map[string]any{
			"token": "EMSP-ACC-TOKEN",
			"url":   "http://emsp.acceptance.local/ocpi/versions",
			"roles": []map[string]any{{"role": "EMSP", "party_id": "TST", "country_code": "TR"}},
		})
		if err != nil || code != http.StatusCreated {
			return fmt.Errorf("credentials failed code=%d err=%v", code, err)
		}
		tok := cred["data"].(map[string]any)["token"].(string)
		w.AuthHeader = "Token " + tok
		return nil
	})

	reg.Register(`^the eMSP queries locations and tariffs$`, func(w *World, _ []string) error {
		for _, path := range []string{"/ocpi/2.2.1/locations", "/ocpi/2.2.1/tariffs"} {
			code, out, err := w.doJSON(http.MethodGet, path, w.AuthHeader, nil)
			if err != nil || code != http.StatusOK || len(out["data"].([]any)) == 0 {
				return fmt.Errorf("%s failed code=%d err=%v", path, code, err)
			}
		}
		return nil
	})

	reg.Register(`^the eMSP authorizes token "([^"]+)" at location "([^"]+)"$`, func(w *World, m []string) error {
		code, out, err := w.doJSON(http.MethodPost, "/ocpi/2.2.1/tokens/TR/TST/"+m[1]+"/authorize", w.AuthHeader, map[string]any{
			"location_id": m[2],
		})
		if err != nil || code != http.StatusOK {
			return fmt.Errorf("token authorize failed code=%d err=%v", code, err)
		}
		if out["data"].(map[string]any)["allowed"] != "ALLOWED" {
			return fmt.Errorf("expected ALLOWED, got %v", out["data"])
		}
		return nil
	})

	reg.Register(`^fault injection rejects the next START_SESSION command$`, func(w *World, _ []string) error {
		code, _, err := w.doJSON(http.MethodPost, "/_mock/rules", "", map[string]any{
			"operation": "command",
			"when":      map[string]any{"path.command": "START_SESSION"},
			"do":        map[string]any{"command_result": "REJECTED"},
			"times":     1,
		})
		if err != nil || code != http.StatusCreated {
			return fmt.Errorf("fault injection rule failed code=%d err=%v", code, err)
		}
		return nil
	})

	reg.Register(`^the eMSP starts a session at location "([^"]+)" EVSE "([^"]+)"$`, func(w *World, m []string) error {
		code, out, err := w.doJSON(http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", w.AuthHeader, map[string]any{
			"location_id": m[1],
			"evse_uid":    m[2],
			"token":       map[string]any{"uid": "TOK-ACC-01", "type": "APP_USER"},
		})
		if err != nil || code != http.StatusOK {
			return fmt.Errorf("START_SESSION failed code=%d err=%v", code, err)
		}
		data := out["data"].(map[string]any)
		w.LastCmdResult, _ = data["result"].(string)
		w.ActiveSessionID, _ = data["session_id"].(string)
		return nil
	})

	reg.Register(`^the eMSP stops the active session with ([0-9.]+) kWh over ([0-9]+) minutes$`, func(w *World, m []string) error {
		kwh, _ := strconv.ParseFloat(m[1], 64)
		mins, _ := strconv.Atoi(m[2])
		code, out, err := w.doJSON(http.MethodPost, "/ocpi/2.2.1/commands/STOP_SESSION", w.AuthHeader, map[string]any{
			"session_id":       w.ActiveSessionID,
			"kwh":              kwh,
			"duration_minutes": mins,
		})
		if err != nil || code != http.StatusOK {
			return fmt.Errorf("STOP_SESSION failed code=%d err=%v", code, err)
		}
		w.LastCmdResult, _ = out["data"].(map[string]any)["result"].(string)
		return nil
	})

	reg.Register(`^the last command result is "([^"]+)"$`, func(w *World, m []string) error {
		if w.LastCmdResult != m[1] {
			return fmt.Errorf("expected command result %q, got %q", m[1], w.LastCmdResult)
		}
		return nil
	})

	reg.Register(`^the CPO records ([0-9]+) completed sessions and ([0-9]+) CDRs$`, func(w *World, m []string) error {
		wantSess, _ := strconv.Atoi(m[1])
		wantCDRs, _ := strconv.Atoi(m[2])
		_, sOut, err := w.doJSON(http.MethodGet, "/ocpi/2.2.1/sessions", w.AuthHeader, nil)
		if err != nil {
			return err
		}
		_, cOut, err := w.doJSON(http.MethodGet, "/ocpi/2.2.1/cdrs", w.AuthHeader, nil)
		if err != nil {
			return err
		}
		sessions := sOut["data"].([]any)
		cdrs := cOut["data"].([]any)
		completed := 0
		for _, item := range sessions {
			if item.(map[string]any)["status"] == "COMPLETED" {
				completed++
			}
		}
		if completed != wantSess || len(cdrs) != wantCDRs {
			return fmt.Errorf("expected %d completed sessions and %d CDRs, got %d and %d", wantSess, wantCDRs, completed, len(cdrs))
		}
		return nil
	})

	reg.Register(`^a default corridor EV with a valid GIREVE Plug&Charge certificate$`, func(w *World, _ []string) error {
		w.Vehicle = replay.DefaultVehicle()
		w.Vehicle.InitialSoc = 0.75
		w.ContractCert = &iso15118.ContractCertificate{
			EMAID:           "TR-TST-C00001-9",
			PCID:            "PCID-ACC-001",
			IssuerCN:        "EV-PNC-MO-CA-1",
			SerialNumber:    "SN-ACC-001",
			Pool:            "GIREVE_CCP",
			NotBefore:       time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			NotAfter:        time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC),
			ISO15118Version: "ISO_15118_2",
			ChainTrusted:    true,
		}
		return nil
	})

	reg.Register(`^the Istanbul-Ankara corridor trip replay executes with no faults$`, func(w *World, _ []string) error {
		rep := replay.ReplayIstanbulAnkaraTrip(w.Vehicle, nil, w.ContractCert, nil, time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC))
		w.CorridorReport = &rep
		return nil
	})

	reg.Register(`^the Istanbul-Ankara corridor trip replay executes with fault "([^"]+)" on EVSE "([^"]+)"$`, func(w *World, m []string) error {
		rep := replay.ReplayIstanbulAnkaraTrip(w.Vehicle, nil, w.ContractCert, map[string]string{m[2]: m[1]}, time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC))
		w.CorridorReport = &rep
		return nil
	})

	reg.Register(`^the corridor trip completes with at least ([0-9]+) Plug&Charge successes$`, func(w *World, m []string) error {
		minOK, _ := strconv.Atoi(m[1])
		if w.CorridorReport == nil || !w.CorridorReport.Completed || w.CorridorReport.PncSuccesses < minOK {
			return fmt.Errorf("expected completed trip with >= %d PnC successes, got %+v", minOK, w.CorridorReport)
		}
		return nil
	})

	reg.Register(`^the corridor trip completes with at least ([0-9]+) Plug&Charge fallbacks$`, func(w *World, m []string) error {
		minFB, _ := strconv.Atoi(m[1])
		if w.CorridorReport == nil || !w.CorridorReport.Completed || w.CorridorReport.FallbacksUsed < minFB {
			return fmt.Errorf("expected completed trip with >= %d PnC fallbacks, got %+v", minFB, w.CorridorReport)
		}
		return nil
	})

	return reg
}

// RunFeature executes every scenario in spec using isolated World instances.
func RunFeature(spec FeatureSpec, reg *StepRegistry) SuiteReport {
	report := SuiteReport{
		WorkflowID: WorkflowIDPattern,
		Feature:    spec.Title,
		Results:    make([]ScenarioRun, 0, len(spec.Scenarios)),
	}
	for _, sc := range spec.Scenarios {
		world := &World{}
		run := ScenarioRun{ID: sc.ID, Name: sc.Name, Status: "passed"}
		for _, st := range sc.Steps {
			run.StepsExecuted++
			if err := reg.Execute(world, st); err != nil {
				run.Status = "failed"
				run.Error = err.Error()
				break
			}
		}
		if run.Status == "passed" {
			report.Passed++
		} else {
			report.Failed++
		}
		report.Results = append(report.Results, run)
	}
	return report
}

// LoadRatchet reads and validates the monotonic passing-scenario ratchet lockfile.
func LoadRatchet(path string) (RatchetLock, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return RatchetLock{}, fmt.Errorf("read ratchet lockfile %s: %w", path, err)
	}
	var lock RatchetLock
	if err := json.Unmarshal(raw, &lock); err != nil {
		return RatchetLock{}, fmt.Errorf("decode ratchet lockfile %s: %w", path, err)
	}
	if lock.WorkflowID == "" {
		return RatchetLock{}, fmt.Errorf("ratchet lockfile missing workflow_id")
	}
	return lock, nil
}

// VerifyRatchet enforces "a passing scenario never fails again" fail-closed.
func VerifyRatchet(lock RatchetLock, report SuiteReport) error {
	byID := make(map[string]ScenarioRun, len(report.Results))
	for _, res := range report.Results {
		byID[res.ID] = res
	}
	for _, lockedID := range lock.LockedPassingScenarios {
		res, ok := byID[lockedID]
		if !ok {
			return fmt.Errorf("REGRESSION_MISSING_LOCKED_SCENARIO: locked passing scenario %q is missing or skipped", lockedID)
		}
		if res.Status != "passed" {
			return fmt.Errorf("REGRESSION_LOCKED_SCENARIO_FAILED: locked passing scenario %q regressed (%s)", lockedID, res.Error)
		}
	}
	if report.Failed > 0 {
		return fmt.Errorf("SCENARIO_FAILURE: %d scenario(s) failed", report.Failed)
	}
	return nil
}
