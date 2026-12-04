package cpo

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func doJSON(t *testing.T, h http.Handler, method, path, auth string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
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
	return rec
}

func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func registerCPO(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := doJSON(t, h, http.MethodPost, "/ocpi/2.2.1/credentials", "Token CPO-TOKEN-A", map[string]any{
		"token": "EMSP-TOKEN-1",
		"url":   "http://emsp/ocpi/versions",
		"roles": []map[string]any{{"role": "EMSP", "party_id": "TST", "country_code": "TR"}},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("credentials status=%d body=%s", rec.Code, rec.Body.String())
	}
	m := decodeMap(t, rec)
	data := m["data"].(map[string]any)
	return "Token " + data["token"].(string)
}

func TestCPOCredentialsLocationsSessionAndCDRFlow(t *testing.T) {
	h, _, _ := NewHandler("http://cpo")

	ver := doJSON(t, h, http.MethodGet, "/ocpi/versions", "", nil)
	if ver.Code != http.StatusOK {
		t.Fatalf("versions code=%d", ver.Code)
	}
	verData := decodeMap(t, ver)["data"].([]any)
	if verData[0].(map[string]any)["version"] != "2.2.1" {
		t.Fatalf("unexpected version payload: %v", verData)
	}

	if unauth := doJSON(t, h, http.MethodGet, "/ocpi/2.2.1/locations", "", nil); unauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauth.Code)
	}

	authHeader := registerCPO(t, h)
	locs := decodeMap(t, doJSON(t, h, http.MethodGet, "/ocpi/2.2.1/locations", authHeader, nil))["data"].([]any)
	if len(locs) != 2 {
		t.Fatalf("expected 2 locations, got %d", len(locs))
	}

	tokAuth := decodeMap(t, doJSON(t, h, http.MethodPost, "/ocpi/2.2.1/tokens/TR/TST/TOK-1/authorize", authHeader, map[string]any{
		"location_id": "LOC-BOLU-01",
	}))["data"].(map[string]any)
	if tokAuth["allowed"] != "ALLOWED" {
		t.Fatalf("expected ALLOWED, got %v", tokAuth)
	}

	start := decodeMap(t, doJSON(t, h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", authHeader, map[string]any{
		"location_id": "LOC-BOLU-01",
		"evse_uid":    "TR*ZES*E30001",
		"token":       map[string]any{"uid": "TOK-1", "type": "APP_USER"},
	}))["data"].(map[string]any)
	if start["result"] != "ACCEPTED" {
		t.Fatalf("expected ACCEPTED start, got %v", start)
	}
	sid := start["session_id"].(string)

	stop := decodeMap(t, doJSON(t, h, http.MethodPost, "/ocpi/2.2.1/commands/STOP_SESSION", authHeader, map[string]any{
		"session_id":       sid,
		"kwh":              40.0,
		"duration_minutes": 20,
	}))["data"].(map[string]any)
	if stop["result"] != "ACCEPTED" {
		t.Fatalf("expected ACCEPTED stop, got %v", stop)
	}

	sessions := decodeMap(t, doJSON(t, h, http.MethodGet, "/ocpi/2.2.1/sessions", authHeader, nil))["data"].([]any)
	cdrs := decodeMap(t, doJSON(t, h, http.MethodGet, "/ocpi/2.2.1/cdrs", authHeader, nil))["data"].([]any)
	if len(sessions) != 1 || sessions[0].(map[string]any)["status"] != "COMPLETED" {
		t.Fatalf("unexpected sessions: %v", sessions)
	}
	if len(cdrs) != 1 || cdrs[0].(map[string]any)["total_energy"] != 40.0 {
		t.Fatalf("unexpected cdrs: %v", cdrs)
	}
}

func TestCPOFailureInjectionRules(t *testing.T) {
	h, _, _ := NewHandler("http://cpo")
	authHeader := registerCPO(t, h)

	r := doJSON(t, h, http.MethodPost, "/_mock/rules", "", map[string]any{
		"operation": "command",
		"when":      map[string]any{},
		"do":        map[string]any{"command_result": "REJECTED"},
		"times":     1,
	})
	if r.Code != http.StatusCreated {
		t.Fatalf("rule create code=%d", r.Code)
	}

	res := decodeMap(t, doJSON(t, h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", authHeader, map[string]any{
		"location_id": "LOC-BOLU-01",
		"evse_uid":    "TR*ZES*E30001",
		"token":       map[string]any{"uid": "T1"},
	}))["data"].(map[string]any)
	if res["result"] != "REJECTED" {
		t.Fatalf("expected REJECTED, got %v", res)
	}

	doJSON(t, h, http.MethodPost, "/_mock/rules", "", map[string]any{
		"operation": "tariffs-get",
		"when":      map[string]any{},
		"do":        map[string]any{"http_status": 503},
		"times":     1,
	})
	if rec := doJSON(t, h, http.MethodGet, "/ocpi/2.2.1/tariffs", authHeader, nil); rec.Code != 503 {
		t.Fatalf("expected 503 injected tariffs, got %d", rec.Code)
	}

	st := New(nil, "http://cpo")
	loc, ev := st.FindEvse("LOC-BOLU-01", "TR*ZES*E30001")
	if loc == nil || ev == nil || ev["status"] != "AVAILABLE" {
		t.Fatalf("expected seeded EVSE, got loc=%+v ev=%+v", loc, ev)
	}
	if missingLoc, missingEv := st.FindEvse("DOES_NOT_EXIST", ""); missingLoc != nil || missingEv != nil {
		t.Fatal("expected nil for missing location")
	}
	if auth := st.AuthorizeToken("TOK-ALLOWED", "LOC-BOLU-01"); auth["allowed"] != "ALLOWED" {
		t.Fatalf("expected ALLOWED for valid location, got %v", auth)
	}
	if auth := st.AuthorizeToken("TOK-ALLOWED", "UNKNOWN_LOC"); auth["allowed"] != "NOT_ALLOWED" {
		t.Fatalf("expected NOT_ALLOWED for unknown location, got %v", auth)
	}
}
