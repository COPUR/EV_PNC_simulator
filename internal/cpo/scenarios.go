package cpo

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"
)

const (
	// WorkflowIDPattern is the canonical PLT-35 / UC-PLT-36 workflow trace identifier.
	WorkflowIDPattern = "/plt/ocpi-cpo-simulator/evpnc-platform-infra/mvp-1/ocpi-221-ci-simulator/v01/run-cpo-simulator"

	ScenarioHappyPath     = "happy_path"
	ScenarioRejectedStart = "rejected_start"
	ScenarioLateCDR       = "late_cdr"
)

// ScenarioResult captures the deterministic outcome of a scripted OCPI 2.2.1 CPO CI scenario.
type ScenarioResult struct {
	Scenario            string   `json:"scenario"`
	WorkflowID          string   `json:"workflow_id"`
	Status              string   `json:"status"`
	Steps               []string `json:"steps"`
	CommandResult       string   `json:"command_result,omitempty"`
	SessionID           string   `json:"session_id,omitempty"`
	CDRID               string   `json:"cdr_id,omitempty"`
	CDRCountBeforeFlush int      `json:"cdr_count_before_flush"`
	CDRCountAfterFlush  int      `json:"cdr_count_after_flush"`
}

// AvailableScenarios returns the ordered list of supported CI scripted scenarios.
func AvailableScenarios() []string {
	return []string{ScenarioHappyPath, ScenarioRejectedStart, ScenarioLateCDR}
}

// RunScenario executes one named scripted OCPI 2.2.1 CPO scenario via HTTP calls against h.
func RunScenario(h http.Handler, sim *Simulator, name string) (ScenarioResult, error) {
	switch name {
	case ScenarioHappyPath:
		return runHappyPath(h)
	case ScenarioRejectedStart:
		return runRejectedStart(h)
	case ScenarioLateCDR:
		return runLateCDR(h, sim)
	default:
		return ScenarioResult{}, fmt.Errorf("unknown CPO scenario %q (valid: %v)", name, AvailableScenarios())
	}
}

func scenarioReq(h http.Handler, method, path, auth string, body any) (int, map[string]any, error) {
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
	h.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			return rec.Code, nil, fmt.Errorf("%s %s decode: %w", method, path, err)
		}
	}
	return rec.Code, out, nil
}

func handshakeAndDiscover(h http.Handler) (string, []string, error) {
	steps := []string{}
	code, ver, err := scenarioReq(h, http.MethodGet, "/ocpi/versions", "", nil)
	if err != nil || code != http.StatusOK || ver["data"] == nil {
		return "", steps, fmt.Errorf("versions discovery failed (code=%d err=%v)", code, err)
	}
	steps = append(steps, "versions")

	code, cred, err := scenarioReq(h, http.MethodPost, "/ocpi/2.2.1/credentials", "Token CPO-TOKEN-A", map[string]any{
		"token": "EMSP-CI-TOKEN",
		"url":   "http://emsp.ci/ocpi/versions",
		"roles": []map[string]any{{"role": "EMSP", "party_id": "TST", "country_code": "TR"}},
	})
	if err != nil || code != http.StatusCreated {
		return "", steps, fmt.Errorf("credentials handshake failed (code=%d err=%v)", code, err)
	}
	credData, _ := cred["data"].(map[string]any)
	cpoTok, _ := credData["token"].(string)
	if cpoTok == "" {
		return "", steps, fmt.Errorf("credentials response missing token")
	}
	authHdr := "Token " + cpoTok
	steps = append(steps, "credentials")

	for _, mod := range []string{"locations", "tariffs"} {
		code, payload, err := scenarioReq(h, http.MethodGet, "/ocpi/2.2.1/"+mod, authHdr, nil)
		if err != nil || code != http.StatusOK || payload["data"] == nil {
			return "", steps, fmt.Errorf("fetch %s failed (code=%d err=%v)", mod, code, err)
		}
		steps = append(steps, mod)
	}
	return authHdr, steps, nil
}

func runHappyPath(h http.Handler) (ScenarioResult, error) {
	authHdr, steps, err := handshakeAndDiscover(h)
	if err != nil {
		return ScenarioResult{}, err
	}

	code, tokRes, err := scenarioReq(h, http.MethodPost, "/ocpi/2.2.1/tokens/TR/TST/TOK-CI-HAPPY/authorize", authHdr, map[string]any{
		"location_id": "LOC-BOLU-01",
	})
	if err != nil || code != http.StatusOK {
		return ScenarioResult{}, fmt.Errorf("token authorize failed (code=%d err=%v)", code, err)
	}
	if tokData, _ := tokRes["data"].(map[string]any); tokData["allowed"] != "ALLOWED" {
		return ScenarioResult{}, fmt.Errorf("expected ALLOWED token, got %v", tokData)
	}
	steps = append(steps, "token_authorize")

	code, startRes, err := scenarioReq(h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", authHdr, map[string]any{
		"location_id":             "LOC-BOLU-01",
		"evse_uid":                "TR*ZES*E30001",
		"authorization_reference": "AUTH-CI-HAPPY",
		"token":                   map[string]any{"uid": "TOK-CI-HAPPY", "type": "APP_USER"},
	})
	if err != nil || code != http.StatusOK {
		return ScenarioResult{}, fmt.Errorf("START_SESSION failed (code=%d err=%v)", code, err)
	}
	startData, _ := startRes["data"].(map[string]any)
	cmdResult, _ := startData["result"].(string)
	sid, _ := startData["session_id"].(string)
	if cmdResult != "ACCEPTED" || sid == "" {
		return ScenarioResult{}, fmt.Errorf("expected ACCEPTED start with session_id, got %v", startData)
	}
	steps = append(steps, "start_session")

	code, stopRes, err := scenarioReq(h, http.MethodPost, "/ocpi/2.2.1/commands/STOP_SESSION", authHdr, map[string]any{
		"session_id":       sid,
		"kwh":              36.0,
		"duration_minutes": 18,
	})
	if err != nil || code != http.StatusOK {
		return ScenarioResult{}, fmt.Errorf("STOP_SESSION failed (code=%d err=%v)", code, err)
	}
	stopData, _ := stopRes["data"].(map[string]any)
	cdrID, _ := stopData["cdr_id"].(string)
	if stopData["result"] != "ACCEPTED" || cdrID == "" {
		return ScenarioResult{}, fmt.Errorf("expected ACCEPTED stop with immediate cdr_id, got %v", stopData)
	}
	steps = append(steps, "stop_session")

	_, cdrsRes, err := scenarioReq(h, http.MethodGet, "/ocpi/2.2.1/cdrs", authHdr, nil)
	if err != nil {
		return ScenarioResult{}, err
	}
	cdrs, _ := cdrsRes["data"].([]any)
	if len(cdrs) != 1 {
		return ScenarioResult{}, fmt.Errorf("expected 1 CDR after happy_path, got %d", len(cdrs))
	}
	steps = append(steps, "cdrs_verified")

	return ScenarioResult{
		Scenario:            ScenarioHappyPath,
		WorkflowID:          WorkflowIDPattern,
		Status:              "passed",
		Steps:               steps,
		CommandResult:       cmdResult,
		SessionID:           sid,
		CDRID:               cdrID,
		CDRCountBeforeFlush: len(cdrs),
		CDRCountAfterFlush:  len(cdrs),
	}, nil
}

func runRejectedStart(h http.Handler) (ScenarioResult, error) {
	authHdr, steps, err := handshakeAndDiscover(h)
	if err != nil {
		return ScenarioResult{}, err
	}

	code, _, err := scenarioReq(h, http.MethodPost, "/_mock/rules", "", map[string]any{
		"operation": "command",
		"when":      map[string]any{"path.command": "START_SESSION"},
		"do":        map[string]any{"command_result": "REJECTED"},
		"times":     1,
	})
	if err != nil || code != http.StatusCreated {
		return ScenarioResult{}, fmt.Errorf("inject rejected_start rule failed (code=%d err=%v)", code, err)
	}
	steps = append(steps, "inject_rejected_start")

	code, startRes, err := scenarioReq(h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", authHdr, map[string]any{
		"location_id": "LOC-BOLU-01",
		"evse_uid":    "TR*ZES*E30001",
		"token":       map[string]any{"uid": "TOK-CI-REJ", "type": "APP_USER"},
	})
	if err != nil || code != http.StatusOK {
		return ScenarioResult{}, fmt.Errorf("START_SESSION failed (code=%d err=%v)", code, err)
	}
	startData, _ := startRes["data"].(map[string]any)
	cmdResult, _ := startData["result"].(string)
	if cmdResult != "REJECTED" {
		return ScenarioResult{}, fmt.Errorf("expected REJECTED command result, got %v", startData)
	}
	steps = append(steps, "start_rejected_verified")

	_, sessRes, err := scenarioReq(h, http.MethodGet, "/ocpi/2.2.1/sessions", authHdr, nil)
	if err != nil {
		return ScenarioResult{}, err
	}
	sessions, _ := sessRes["data"].([]any)
	if len(sessions) != 0 {
		return ScenarioResult{}, fmt.Errorf("expected 0 sessions after rejected start, got %d", len(sessions))
	}

	return ScenarioResult{
		Scenario:      ScenarioRejectedStart,
		WorkflowID:    WorkflowIDPattern,
		Status:        "passed",
		Steps:         steps,
		CommandResult: cmdResult,
	}, nil
}

func runLateCDR(h http.Handler, sim *Simulator) (ScenarioResult, error) {
	if sim != nil {
		sim.SetLateCDRDelay(5 * time.Minute)
	}
	authHdr, steps, err := handshakeAndDiscover(h)
	if err != nil {
		return ScenarioResult{}, err
	}

	code, startRes, err := scenarioReq(h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", authHdr, map[string]any{
		"location_id":             "LOC-BOLU-01",
		"evse_uid":                "TR*ZES*E30001",
		"authorization_reference": "AUTH-CI-LATE",
		"token":                   map[string]any{"uid": "TOK-CI-LATE", "type": "APP_USER"},
	})
	if err != nil || code != http.StatusOK {
		return ScenarioResult{}, fmt.Errorf("START_SESSION failed (code=%d err=%v)", code, err)
	}
	startData, _ := startRes["data"].(map[string]any)
	sid, _ := startData["session_id"].(string)
	if startData["result"] != "ACCEPTED" || sid == "" {
		return ScenarioResult{}, fmt.Errorf("expected ACCEPTED start, got %v", startData)
	}
	steps = append(steps, "start_session")

	code, stopRes, err := scenarioReq(h, http.MethodPost, "/ocpi/2.2.1/commands/STOP_SESSION", authHdr, map[string]any{
		"session_id":       sid,
		"kwh":              28.0,
		"duration_minutes": 15,
		"cdr_delay_ms":     300000,
	})
	if err != nil || code != http.StatusOK {
		return ScenarioResult{}, fmt.Errorf("STOP_SESSION failed (code=%d err=%v)", code, err)
	}
	stopData, _ := stopRes["data"].(map[string]any)
	if stopData["result"] != "ACCEPTED" || stopData["cdr_status"] != "PENDING" {
		return ScenarioResult{}, fmt.Errorf("expected ACCEPTED stop with PENDING cdr_status, got %v", stopData)
	}
	steps = append(steps, "stop_session_cdr_deferred")

	_, cdrsBeforeRes, err := scenarioReq(h, http.MethodGet, "/ocpi/2.2.1/cdrs", authHdr, nil)
	if err != nil {
		return ScenarioResult{}, err
	}
	cdrsBefore, _ := cdrsBeforeRes["data"].([]any)
	if len(cdrsBefore) != 0 {
		return ScenarioResult{}, fmt.Errorf("expected 0 CDRs before late-CDR flush, got %d", len(cdrsBefore))
	}
	steps = append(steps, "late_cdr_window_verified")

	code, _, err = scenarioReq(h, http.MethodPost, "/_mock/cdrs/flush", "", nil)
	if err != nil || code != http.StatusOK {
		return ScenarioResult{}, fmt.Errorf("flush pending CDRs failed (code=%d err=%v)", code, err)
	}
	// Idempotent second flush must not duplicate the CDR
	_, _, _ = scenarioReq(h, http.MethodPost, "/_mock/cdrs/flush", "", nil)

	_, cdrsAfterRes, err := scenarioReq(h, http.MethodGet, "/ocpi/2.2.1/cdrs", authHdr, nil)
	if err != nil {
		return ScenarioResult{}, err
	}
	cdrsAfter, _ := cdrsAfterRes["data"].([]any)
	if len(cdrsAfter) != 1 {
		return ScenarioResult{}, fmt.Errorf("expected 1 CDR after late-CDR flush, got %d", len(cdrsAfter))
	}
	cdrObj, _ := cdrsAfter[0].(map[string]any)
	cdrID, _ := cdrObj["id"].(string)
	steps = append(steps, "late_cdr_emitted_idempotently")

	return ScenarioResult{
		Scenario:            ScenarioLateCDR,
		WorkflowID:          WorkflowIDPattern,
		Status:              "passed",
		Steps:               steps,
		CommandResult:       "ACCEPTED",
		SessionID:           sid,
		CDRID:               cdrID,
		CDRCountBeforeFlush: len(cdrsBefore),
		CDRCountAfterFlush:  len(cdrsAfter),
	}, nil
}
