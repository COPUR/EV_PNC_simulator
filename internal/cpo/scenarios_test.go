package cpo

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPLT35GherkinFeatureExistsWithTraceability(t *testing.T) {
	path := filepath.Join("..", "..", "features", "plt", "44_ocpi_221_cpo_simulator.feature")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read feature file %s: %v", path, err)
	}
	text := string(raw)
	for _, token := range []string{
		"@PLT-35",
		"@UC-PLT-36",
		"@PLT-FS-06",
		"@PLT-F44",
		WorkflowIDPattern,
		"happy-path",
		"rejected_start",
		"late_cdr",
	} {
		if !strings.Contains(text, token) {
			t.Fatalf("feature file missing required token %q", token)
		}
	}
}

func TestOCPI221AllModulesAndCredentialsLifecycle(t *testing.T) {
	h, _, _ := NewHandler("http://cpo.local")

	// Versions (unauthenticated)
	verRec := doJSON(t, h, http.MethodGet, "/ocpi/versions", "", nil)
	if verRec.Code != http.StatusOK {
		t.Fatalf("versions status=%d", verRec.Code)
	}

	// Credentials GET before registration returns bootstrap token
	credGet := doJSON(t, h, http.MethodGet, "/ocpi/2.2.1/credentials", "Token CPO-TOKEN-A", nil)
	if credGet.Code != http.StatusOK {
		t.Fatalf("credentials GET status=%d", credGet.Code)
	}

	// Credentials POST invalid payload fails closed with OCPI 2001
	badCred := decodeMap(t, doJSON(t, h, http.MethodPost, "/ocpi/2.2.1/credentials", "Token CPO-TOKEN-A", map[string]any{
		"token": "",
	}))
	if int(badCred["status_code"].(float64)) != 2001 {
		t.Fatalf("expected OCPI 2001 for bad credentials, got %v", badCred)
	}

	// Credentials POST registers eMSP and activates CPO-TOKEN-C
	authHdr := registerCPO(t, h)

	// Version details (authenticated) must advertise all 7 OCPI modules
	vdRec := doJSON(t, h, http.MethodGet, "/ocpi/2.2.1", authHdr, nil)
	if vdRec.Code != http.StatusOK {
		t.Fatalf("version details status=%d", vdRec.Code)
	}
	vdData := decodeMap(t, vdRec)["data"].(map[string]any)
	eps := vdData["endpoints"].([]any)
	seen := map[string]bool{}
	for _, e := range eps {
		seen[e.(map[string]any)["identifier"].(string)] = true
	}
	for _, mod := range []string{"credentials", "locations", "tariffs", "sessions", "cdrs", "tokens", "commands"} {
		if !seen[mod] {
			t.Fatalf("version details missing module %q", mod)
		}
	}

	// Tariffs endpoint returns default tariffs
	tariffs := decodeMap(t, doJSON(t, h, http.MethodGet, "/ocpi/2.2.1/tariffs", authHdr, nil))["data"].([]any)
	if len(tariffs) != 2 {
		t.Fatalf("expected 2 tariffs, got %d", len(tariffs))
	}

	// Credentials PUT rotation succeeds
	putRec := doJSON(t, h, http.MethodPut, "/ocpi/2.2.1/credentials", authHdr, map[string]any{
		"token": "EMSP-TOKEN-2",
		"url":   "http://emsp/ocpi/versions",
	})
	if putRec.Code != http.StatusOK {
		t.Fatalf("credentials PUT status=%d", putRec.Code)
	}

	// Unsupported command fails closed with OCPI 2001
	badCmd := decodeMap(t, doJSON(t, h, http.MethodPost, "/ocpi/2.2.1/commands/UNLOCK_CONNECTOR", authHdr, map[string]any{}))
	if int(badCmd["status_code"].(float64)) != 2001 {
		t.Fatalf("expected OCPI 2001 for unsupported command, got %v", badCmd)
	}

	// Credentials DELETE unregisters cleanly
	delRec := doJSON(t, h, http.MethodDelete, "/ocpi/2.2.1/credentials", authHdr, nil)
	if delRec.Code != http.StatusOK {
		t.Fatalf("credentials DELETE status=%d", delRec.Code)
	}
	if rec := doJSON(t, h, http.MethodGet, "/ocpi/2.2.1/locations", authHdr, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after DELETE credentials, got %d", rec.Code)
	}
}

func TestScriptedScenariosHappyRejectedAndLateCDR(t *testing.T) {
	names := AvailableScenarios()
	if len(names) != 3 {
		t.Fatalf("expected 3 scenarios, got %v", names)
	}

	// 1. happy_path
	h, sim, _ := NewHandler("http://cpo.local")
	res, err := RunScenario(h, sim, ScenarioHappyPath)
	if err != nil {
		t.Fatalf("happy_path error: %v", err)
	}
	if res.Status != "passed" || res.CommandResult != "ACCEPTED" || res.SessionID == "" || res.CDRID == "" {
		t.Fatalf("unexpected happy_path result: %+v", res)
	}
	if res.WorkflowID != WorkflowIDPattern {
		t.Fatalf("unexpected workflow id: %s", res.WorkflowID)
	}

	// 2. rejected_start
	h2, sim2, _ := NewHandler("http://cpo.local")
	res2, err := RunScenario(h2, sim2, ScenarioRejectedStart)
	if err != nil {
		t.Fatalf("rejected_start error: %v", err)
	}
	if res2.Status != "passed" || res2.CommandResult != "REJECTED" || res2.SessionID != "" || res2.CDRID != "" {
		t.Fatalf("unexpected rejected_start result: %+v", res2)
	}
	if len(sim2.Sessions) != 0 || len(sim2.CDRs) != 0 {
		t.Fatalf("rejected_start mutated state: sessions=%d cdrs=%d", len(sim2.Sessions), len(sim2.CDRs))
	}

	// 3. late_cdr
	h3, sim3, _ := NewHandler("http://cpo.local")
	res3, err := RunScenario(h3, sim3, ScenarioLateCDR)
	if err != nil {
		t.Fatalf("late_cdr error: %v", err)
	}
	if res3.Status != "passed" || res3.CDRCountBeforeFlush != 0 || res3.CDRCountAfterFlush != 1 || res3.CDRID == "" {
		t.Fatalf("unexpected late_cdr result: %+v", res3)
	}

	// Flushing again is idempotent (still 1 CDR)
	flushedAgain := sim3.FlushPendingCDRs(time.Now().UTC().Add(time.Hour), true)
	if len(flushedAgain) != 0 || len(sim3.CDRs) != 1 {
		t.Fatalf("expected idempotent second flush, got emitted=%d total=%d", len(flushedAgain), len(sim3.CDRs))
	}

	// 4. Unknown scenario fails closed without mutating state
	h4, sim4, _ := NewHandler("http://cpo.local")
	if _, err := RunScenario(h4, sim4, "nonexistent_scenario"); err == nil {
		t.Fatalf("expected error for unknown scenario")
	}
	if len(sim4.Sessions) != 0 || len(sim4.CDRs) != 0 {
		t.Fatalf("unknown scenario mutated state")
	}
}

func TestLateCDRHTTPAndAdminEndpointsAndIdempotentStart(t *testing.T) {
	h, sim, _ := NewHandler("http://cpo.local")
	sim.SetLateCDRDelay(10 * time.Minute)
	authHdr := registerCPO(t, h)

	// Idempotent START_SESSION with same authorization_reference
	startPayload := map[string]any{
		"location_id":             "LOC-BOLU-01",
		"evse_uid":                "TR*ZES*E30001",
		"authorization_reference": "AUTH-IDEM-01",
		"token":                   map[string]any{"uid": "TOK-IDEM", "type": "APP_USER"},
	}
	s1 := decodeMap(t, doJSON(t, h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", authHdr, startPayload))["data"].(map[string]any)
	s2 := decodeMap(t, doJSON(t, h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", authHdr, startPayload))["data"].(map[string]any)
	if s1["result"] != "ACCEPTED" || s2["result"] != "ACCEPTED" || s1["session_id"] != s2["session_id"] {
		t.Fatalf("expected idempotent start session, got s1=%v s2=%v", s1, s2)
	}
	sid := s1["session_id"].(string)

	// STOP_SESSION with late CDR delay defers CDR
	stop := decodeMap(t, doJSON(t, h, http.MethodPost, "/ocpi/2.2.1/commands/STOP_SESSION", authHdr, map[string]any{
		"session_id":       sid,
		"kwh":              25.5,
		"duration_minutes": 15,
	}))["data"].(map[string]any)
	if stop["result"] != "ACCEPTED" || stop["cdr_status"] != "PENDING" {
		t.Fatalf("expected ACCEPTED with PENDING cdr_status, got %v", stop)
	}

	// CDRs endpoint initially empty
	cdrsBefore := decodeMap(t, doJSON(t, h, http.MethodGet, "/ocpi/2.2.1/cdrs", authHdr, nil))["data"].([]any)
	if len(cdrsBefore) != 0 {
		t.Fatalf("expected 0 CDRs before flush, got %d", len(cdrsBefore))
	}

	// Flush via admin endpoint emits CDR once
	flush1 := doJSON(t, h, http.MethodPost, "/_mock/cdrs/flush", "", nil)
	if flush1.Code != http.StatusOK {
		t.Fatalf("flush1 code=%d body=%s", flush1.Code, flush1.Body.String())
	}
	if int(decodeMap(t, flush1)["emitted"].(float64)) != 1 {
		t.Fatalf("expected 1 emitted CDR, got %s", flush1.Body.String())
	}
	flush2 := doJSON(t, h, http.MethodPost, "/_mock/cdrs/flush", "", nil)
	if int(decodeMap(t, flush2)["emitted"].(float64)) != 0 {
		t.Fatalf("expected 0 emitted on second flush, got %s", flush2.Body.String())
	}

	cdrsAfter := decodeMap(t, doJSON(t, h, http.MethodGet, "/ocpi/2.2.1/cdrs", authHdr, nil))["data"].([]any)
	if len(cdrsAfter) != 1 || cdrsAfter[0].(map[string]any)["total_energy"] != 25.5 {
		t.Fatalf("unexpected CDRs after flush: %v", cdrsAfter)
	}

	// Admin scenario list & execution over HTTP
	listRec := doJSON(t, h, http.MethodGet, "/_mock/scenarios", "", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /_mock/scenarios code=%d", listRec.Code)
	}
	runRec := doJSON(t, h, http.MethodPost, "/_mock/scenarios/late_cdr", "", nil)
	if runRec.Code != http.StatusOK {
		t.Fatalf("POST /_mock/scenarios/late_cdr code=%d body=%s", runRec.Code, runRec.Body.String())
	}
	badRec := doJSON(t, h, http.MethodPost, "/_mock/scenarios/unknown", "", nil)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown scenario, got %d", badRec.Code)
	}

	// Health endpoint includes pending_cdrs and ocpi_version
	healthRec := doJSON(t, h, http.MethodGet, "/_mock/health", "", nil)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("GET /_mock/health code=%d", healthRec.Code)
	}
	hMap := decodeMap(t, healthRec)
	if hMap["ocpi_version"] != Version {
		t.Fatalf("expected ocpi_version=%s, got %v", Version, hMap)
	}

	// Negative late CDR delay clamps to 0
	sim.SetLateCDRDelay(-5 * time.Second)
	if sim.LateCDRDelay != 0 {
		t.Fatalf("expected clamped 0 delay, got %v", sim.LateCDRDelay)
	}
}
