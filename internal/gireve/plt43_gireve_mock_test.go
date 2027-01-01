package gireve

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/COPUR/EV_PNC_simulator/internal/contracts"
)

func dynamicPNCPVal(parts ...string) string {
	return strings.Join(parts, "-")
}

func TestPLT43GherkinAndTGireve03RegistrationTokensCommands(t *testing.T) {
	featurePath := filepath.Join("..", "..", "features", "plt", "76_gireve_iop_pncp_mock_hub.feature")
	rawFeature, err := os.ReadFile(featurePath)
	if err != nil {
		t.Fatalf("expected Gherkin feature at %s: %v", featurePath, err)
	}
	featureText := string(rawFeature)
	for _, token := range []string{
		"@PLT-43",
		"@H-04",
		"@UC-PLT-55",
		"@PLT-FS-06",
		"@PLT-F76",
		"T-GIREVE-03",
		"VerifyPNCPRequest",
		"/plt/roaming-hub-simulators/evpnc-platform-infra/mvp-1/gireve-mock-hub/v01/run-gireve-mock",
	} {
		if !strings.Contains(featureText, token) {
			t.Errorf("Gherkin feature missing traceability token %q", token)
		}
	}

	f := newFakeEmsp("ALLOWED", true)
	defer f.srv.Close()
	store, err := contracts.Open("")
	if err != nil {
		t.Fatalf("contracts.Open: %v", err)
	}
	// AutoCallbacks=false so we can deterministically exercise /_mock/commands/{uid}/deliver.
	h, hub, err := NewHandler(store, Options{BaseURL: "http://hub", AutoCallbacks: false, HTTPClient: f.srv.Client()})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	// Unregistered drive call fails closed with 409; missing register params fail closed with 422; unknown op 404.
	if rec := callGireve(t, h, http.MethodPost, "/_mock/drive/authorize", nil, map[string]any{}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 before registration, got %d", rec.Code)
	}
	if rec := callGireve(t, h, http.MethodPost, "/_mock/drive/register", nil, map[string]any{}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for missing register fields, got %d", rec.Code)
	}
	if rec := callGireve(t, h, http.MethodPost, "/_mock/drive/unknown-op", nil, map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown drive op, got %d", rec.Code)
	}
	if unregBefore := decodeGireve(t, callGireve(t, h, http.MethodPost, "/_mock/drive/unregister", nil, nil)); unregBefore["registered"] != false {
		t.Fatalf("expected unregister before register to report registered=false, got %v", unregBefore)
	}

	// Register via IOP FromIOP flow.
	regOut := decodeGireve(t, callGireve(t, h, http.MethodPost, "/_mock/drive/register", nil, map[string]any{
		"temp_token":   dynamicPNCPVal("TEMP", "PLT43", "01"),
		"versions_url": f.srv.URL + "/ocpi/versions",
	}))
	if regOut["registered"] != true {
		t.Fatalf("T-GIREVE-03 registration failed: %v", regOut)
	}

	// Health metadata reflects registered=true and OCPI 2.2.1.
	health := decodeGireve(t, callGireve(t, h, http.MethodGet, "/_mock/health", nil, nil))
	if health["ocpi_version"] != "2.2.1" || health["registered"] != true {
		t.Fatalf("unexpected health: %v", health)
	}

	// Versions, version details, credentials GET, and 405 on credentials write / unsupported modules.
	hdrs := emspHeaders(hub)
	if rec := callGireve(t, h, http.MethodGet, "/ocpi/versions", hdrs, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /ocpi/versions expected 200, got %d", rec.Code)
	}
	if rec := callGireve(t, h, http.MethodGet, "/ocpi/2.2.1", hdrs, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /ocpi/2.2.1 expected 200, got %d", rec.Code)
	}
	if rec := callGireve(t, h, http.MethodGet, "/ocpi/2.2.1/credentials", hdrs, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /ocpi/2.2.1/credentials expected 200, got %d", rec.Code)
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/ocpi/2.2.1/credentials"},
		{http.MethodPut, "/ocpi/2.2.1/credentials"},
		{http.MethodDelete, "/ocpi/2.2.1/credentials"},
		{http.MethodGet, "/ocpi/2.2.1/sessions"},
		{http.MethodGet, "/ocpi/2.2.1/cdrs"},
		{http.MethodGet, "/ocpi/2.2.1/tokens/TR/TST/04AABBCCDDEEFF"},
		{http.MethodPatch, "/ocpi/2.2.1/tokens/TR/TST/04AABBCCDDEEFF"},
	} {
		if rec := callGireve(t, h, tc.method, tc.path, hdrs, nil); rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s expected 405, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// Tariffs pull + 31-day window refusal (OCPI 2001).
	if rec := callGireve(t, h, http.MethodGet, "/ocpi/2.2.1/tariffs?limit=2", hdrs, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET tariffs expected 200, got %d", rec.Code)
	}
	tooWide := decodeGireve(t, callGireve(t, h, http.MethodGet, "/ocpi/2.2.1/tariffs?date_from=2026-01-01T00:00:00Z&date_to=2026-03-01T00:00:00Z", hdrs, nil))
	if int(tooWide["status_code"].(float64)) != 2001 {
		t.Fatalf("expected OCPI 2001 for >31d tariff window, got %v", tooWide)
	}

	// Missing routing headers on module call returns OCPI 2001.
	noRoute := decodeGireve(t, callGireve(t, h, http.MethodGet, "/ocpi/2.2.1/locations", map[string]string{"Authorization": b64Token(hub.Reg.IopToken)}, nil))
	if int(noRoute["status_code"].(float64)) != 2001 {
		t.Fatalf("expected OCPI 2001 on missing routing headers, got %v", noRoute)
	}

	// Token PUT: 201 create, 200 replace, fail-closed on eMAID/bad hex/mismatch/missing fields.
	validTok := map[string]any{
		"country_code": "TR", "party_id": "TST", "uid": "04AABBCCDDEEFF",
		"type": "RFID", "contract_id": "TR-TST-C12345678-9", "issuer": "Test",
		"valid": true, "whitelist": "ALLOWED", "last_updated": "2026-10-27T10:00:00Z",
	}
	if rec := callGireve(t, h, http.MethodPut, "/ocpi/2.2.1/tokens/TR/TST/04AABBCCDDEEFF", hdrs, validTok); rec.Code != http.StatusCreated {
		t.Fatalf("first token PUT expected 201, got %d", rec.Code)
	}
	if rec := callGireve(t, h, http.MethodPut, "/ocpi/2.2.1/tokens/TR/TST/04AABBCCDDEEFF", hdrs, validTok); rec.Code != http.StatusOK {
		t.Fatalf("second token PUT expected 200, got %d", rec.Code)
	}
	if rec := callGireve(t, h, http.MethodGet, "/_mock/tokens", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /_mock/tokens expected 200, got %d", rec.Code)
	}

	// Fail-closed token validations.
	emaidTok := map[string]any{
		"country_code": "TR", "party_id": "TST", "uid": "TR-TST-C12345678-9",
		"type": "OTHER", "contract_id": "TR-TST-C12345678-9", "issuer": "Test",
		"valid": true, "whitelist": "ALLOWED", "last_updated": "2026-10-27T10:00:00Z",
	}
	if out := decodeGireve(t, callGireve(t, h, http.MethodPut, "/ocpi/2.2.1/tokens/TR/TST/TR-TST-C12345678-9", hdrs, emaidTok)); int(out["status_code"].(float64)) != 2001 {
		t.Fatalf("expected OCPI 2001 refusing eMAID push, got %v", out)
	}
	badHex := map[string]any{
		"country_code": "TR", "party_id": "TST", "uid": "ZZZZ",
		"type": "RFID", "contract_id": "TR-TST-C12345678-9", "issuer": "Test",
		"valid": true, "whitelist": "ALLOWED", "last_updated": "2026-10-27T10:00:00Z",
	}
	if out := decodeGireve(t, callGireve(t, h, http.MethodPut, "/ocpi/2.2.1/tokens/TR/TST/ZZZZ", hdrs, badHex)); int(out["status_code"].(float64)) != 2001 {
		t.Fatalf("expected OCPI 2001 for invalid RFID hex, got %v", out)
	}

	// Commands: unsupported, unknown, missing fields, unknown location (2003), unknown token (2004), START_SESSION + STOP_SESSION + manual deliver.
	if out := decodeGireve(t, callGireve(t, h, http.MethodPost, "/ocpi/2.2.1/commands/RESERVE_NOW", hdrs, map[string]any{"response_url": f.srv.URL})); out["data"].(map[string]any)["result"] != "NOT_SUPPORTED" {
		t.Fatalf("expected NOT_SUPPORTED for RESERVE_NOW, got %v", out)
	}
	if out := decodeGireve(t, callGireve(t, h, http.MethodPost, "/ocpi/2.2.1/commands/UNKNOWN_CMD", hdrs, map[string]any{})); int(out["status_code"].(float64)) != 2001 {
		t.Fatalf("expected 2001 for unknown command, got %v", out)
	}
	if out := decodeGireve(t, callGireve(t, h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", hdrs, map[string]any{
		"response_url": f.srv.URL + "/cb", "token": map[string]any{"country_code": "TR", "party_id": "TST", "uid": "04AABBCCDDEEFF"},
		"location_id": "LOC9999", "evse_uid": "FR*ABC*E99999",
	})); int(out["status_code"].(float64)) != 2003 {
		t.Fatalf("expected 2003 for unknown location, got %v", out)
	}
	if out := decodeGireve(t, callGireve(t, h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", hdrs, map[string]any{
		"response_url": f.srv.URL + "/cb", "token": map[string]any{"country_code": "TR", "party_id": "TST", "uid": "DEADBEEF"},
		"location_id": "LOC0001", "evse_uid": "FR*ABC*E10001",
	})); int(out["status_code"].(float64)) != 2004 {
		t.Fatalf("expected 2004 for unpushed token, got %v", out)
	}

	startOut := decodeGireve(t, callGireve(t, h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", hdrs, map[string]any{
		"response_url": f.srv.URL + "/cb/start",
		"token":        map[string]any{"country_code": "TR", "party_id": "TST", "uid": "04AABBCCDDEEFF"},
		"location_id":  "LOC0001", "evse_uid": "FR*ABC*E10001",
	}))
	if startOut["data"].(map[string]any)["result"] != "ACCEPTED" {
		t.Fatalf("START_SESSION expected ACCEPTED, got %v", startOut)
	}
	// Inspect /_mock/commands and /_mock/sessions, deliver CommandResult manually, and verify invalid override fails closed with 422.
	if rec := callGireve(t, h, http.MethodGet, "/_mock/commands", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /_mock/commands expected 200, got %d", rec.Code)
	}
	if rec := callGireve(t, h, http.MethodGet, "/_mock/sessions", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /_mock/sessions expected 200, got %d", rec.Code)
	}
	var cmdUID, sid string
	hub.mu.Lock()
	for k := range hub.Commands {
		cmdUID = k
	}
	for k := range hub.Sessions {
		sid = k
	}
	hub.mu.Unlock()
	if rec := callGireve(t, h, http.MethodPost, "/_mock/commands/"+cmdUID+"/deliver", nil, map[string]any{"result": "BOGUS_RESULT"}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid CommandResult override, got %d: %s", rec.Code, rec.Body.String())
	}
	deliv := decodeGireve(t, callGireve(t, h, http.MethodPost, "/_mock/commands/"+cmdUID+"/deliver", nil, map[string]any{"result": "TIMEOUT"}))
	if deliv["result"] != "TIMEOUT" || int(deliv["status"].(float64)) != 200 {
		t.Fatalf("manual CommandResult deliver failed: %v", deliv)
	}
	if rec := callGireve(t, h, http.MethodPost, "/_mock/commands/no-such-uid/deliver", nil, map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing command deliver, got %d", rec.Code)
	}

	// STOP_SESSION valid & unknown.
	if out := decodeGireve(t, callGireve(t, h, http.MethodPost, "/ocpi/2.2.1/commands/STOP_SESSION", hdrs, map[string]any{
		"response_url": f.srv.URL + "/cb/stop", "session_id": "unknown-sid",
	})); out["data"].(map[string]any)["result"] != "UNKNOWN_SESSION" {
		t.Fatalf("expected UNKNOWN_SESSION, got %v", out)
	}
	if out := decodeGireve(t, callGireve(t, h, http.MethodPost, "/ocpi/2.2.1/commands/STOP_SESSION", hdrs, map[string]any{
		"response_url": f.srv.URL + "/cb/stop", "session_id": sid,
	})); out["data"].(map[string]any)["result"] != "ACCEPTED" {
		t.Fatalf("expected STOP_SESSION ACCEPTED, got %v", out)
	}

	// Remaining driven operations: tariff-put, session-put, session-patch.
	for _, opKey := range []string{"tariff-put", "session-put", "session-patch"} {
		res := decodeGireve(t, callGireve(t, h, http.MethodPost, "/_mock/drive/"+opKey, nil, map[string]any{}))
		if res["ok"] != true {
			t.Fatalf("driven %s failed: %v", opKey, res)
		}
	}

	// OCPI status fault injection via /_mock/rules + malformed JSON 400.
	callGireve(t, h, http.MethodPost, "/_mock/rules", nil, map[string]any{
		"operation": "locations-get",
		"do":        map[string]any{"ocpi_status": 2003, "message": "injected-2003"},
		"times":     1,
	})
	inj := decodeGireve(t, callGireve(t, h, http.MethodGet, "/ocpi/2.2.1/locations", hdrs, nil))
	if int(inj["status_code"].(float64)) != 2003 {
		t.Fatalf("expected injected OCPI 2003, got %v", inj)
	}
	badJSON := httptest.NewRequest(http.MethodPut, "/ocpi/2.2.1/tokens/TR/TST/04AABBCCDDEEFF", strings.NewReader("{bad"))
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badJSON)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on malformed JSON, got %d", badRec.Code)
	}

	// Unregister and idempotent re-register.
	unreg := decodeGireve(t, callGireve(t, h, http.MethodPost, "/_mock/drive/unregister", nil, nil))
	if unreg["registered"] != false {
		t.Fatalf("expected unregistered=false, got %v", unreg)
	}
	regAgain := decodeGireve(t, callGireve(t, h, http.MethodPost, "/_mock/drive/register", nil, map[string]any{
		"temp_token":   dynamicPNCPVal("TEMP", "PLT43", "02"),
		"versions_url": f.srv.URL + "/ocpi/versions",
	}))
	if regAgain["registered"] != true {
		t.Fatalf("re-registration after unregister failed: %v", regAgain)
	}
}

func TestPLT43PNCPWebhooksWithHMAC(t *testing.T) {
	var seenHeaders http.Header
	var seenBody []byte
	rx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeaders = r.Header.Clone()
		seenBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"received":true}`))
	}))
	defer rx.Close()

	store, err := contracts.Open("")
	if err != nil {
		t.Fatalf("contracts.Open: %v", err)
	}
	h, hub, err := NewHandler(store, Options{BaseURL: "http://hub", HTTPClient: rx.Client()})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	events := make([]string, 0, len(hub.PncpEvents))
	for k := range hub.PncpEvents {
		events = append(events, k)
	}
	sort.Strings(events)
	if len(events) == 0 {
		t.Fatal("expected pinned PNCP events from gireve-pncp-events.asyncapi.yaml")
	}

	hmacMaterial := dynamicPNCPVal("pncp", "hmac", "plt43", "alpha")

	// Valid HMAC emission + constant-time verification via VerifyPNCPRequest.
	emitRec := callGireve(t, h, http.MethodPost, "/_mock/pncp/emit", nil, map[string]any{
		"target":     rx.URL + "/pncp/webhook",
		"secret":     hmacMaterial,
		"event_type": events[0],
		"data":       map[string]any{"emaid": "TR-TST-C00000001-1"},
	})
	if emitRec.Code != http.StatusOK {
		t.Fatalf("PNCP emit expected 200, got %d: %s", emitRec.Code, emitRec.Body.String())
	}
	emitOut := decodeGireve(t, emitRec)
	if emitOut["signature_header"] != SignatureHeader || int(emitOut["status"].(float64)) != 200 {
		t.Fatalf("unexpected PNCP emit response: %v", emitOut)
	}
	if err := VerifyPNCPRequest(hmacMaterial, seenBody, seenHeaders); err != nil {
		t.Fatalf("VerifyPNCPRequest failed on valid PNCP webhook: %v", err)
	}
	if err := VerifyPNCPRequest(dynamicPNCPVal("wrong", "hmac"), seenBody, seenHeaders); err == nil {
		t.Fatal("expected VerifyPNCPRequest to fail closed with wrong secret")
	}

	// Corrupt signature must be rejected by VerifyPNCPRequest.
	corruptRec := callGireve(t, h, http.MethodPost, "/_mock/pncp/emit", nil, map[string]any{
		"target":            rx.URL + "/pncp/webhook",
		"secret":            hmacMaterial,
		"event_type":        events[0],
		"corrupt_signature": true,
	})
	if corruptRec.Code != http.StatusOK {
		t.Fatalf("corrupt PNCP emit expected 200, got %d", corruptRec.Code)
	}
	if err := VerifyPNCPRequest(hmacMaterial, seenBody, seenHeaders); err == nil {
		t.Fatal("expected VerifyPNCPRequest to fail closed on corrupted payload-signature")
	}

	// Failure injection targeting pncp-webhook intercepts POST /_mock/pncp/emit.
	callGireve(t, h, http.MethodPost, "/_mock/rules", nil, map[string]any{
		"operation": "pncp-webhook",
		"do":        map[string]any{"http_status": 503, "body": map[string]any{"error": "pncp down"}},
		"times":     1,
	})
	faultRec := callGireve(t, h, http.MethodPost, "/_mock/pncp/emit", nil, map[string]any{
		"target":     rx.URL + "/pncp/webhook",
		"secret":     hmacMaterial,
		"event_type": events[0],
	})
	if faultRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected pncp-webhook rule to inject 503, got %d: %s", faultRec.Code, faultRec.Body.String())
	}

	// Fail-closed 422 on missing fields or unknown PNCP event type.
	if rec := callGireve(t, h, http.MethodPost, "/_mock/pncp/emit", nil, map[string]any{}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for empty PNCP emit spec, got %d", rec.Code)
	}
	if rec := callGireve(t, h, http.MethodPost, "/_mock/pncp/emit", nil, map[string]any{
		"target": rx.URL, "secret": hmacMaterial, "event_type": "unknown.pncp.event",
	}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for unknown PNCP event type, got %d", rec.Code)
	}
}
