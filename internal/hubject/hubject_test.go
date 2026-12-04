package hubject

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/COPUR/EV_PNC_simulator/internal/contracts"
	"github.com/COPUR/EV_PNC_simulator/internal/schema"
)

const (
	oicpStartPath = "/charging/v21/providers/TRTST/authorize-remote/start"
	oicpStopPath  = "/charging/v21/providers/TRTST/authorize-remote/stop"
	oicpCDRsPath  = "/cdrmgmt/v22/providers/TRTST/get-charge-detail-records-request"
)

func openTestStore(t *testing.T) *contracts.Store {
	t.Helper()
	store, err := contracts.Open("")
	if err != nil {
		t.Fatalf("contracts.Open: %v (run 'make contracts' first)", err)
	}
	return store
}

func newTestHubject(t *testing.T, opts Options) (http.Handler, *State) {
	t.Helper()
	h, st, err := NewHandler(openTestStore(t), opts)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	return h, st
}

func doReq(t *testing.T, h http.Handler, method, path string, headers map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeObj(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("json unmarshal (%d %s): %v", rec.Code, rec.Body.String(), err)
	}
	return out
}

func oicpPath(op OicpOp) string {
	p := strings.ReplaceAll(op.Path, "{operatorID}", "TR*ZES")
	p = strings.ReplaceAll(p, "{providerID}", "TRTST")
	p = strings.ReplaceAll(p, "{externalID}", "TRTST")
	return p
}

func opcpPath(op OpcpOp) string {
	re := regexp.MustCompile(`\{[^}]+\}`)
	return re.ReplaceAllString(op.Path, "abc")
}

func TestOICPContractCoverageAndResponses(t *testing.T) {
	h, st := newTestHubject(t, Options{RequireAuth: true})
	if len(st.OicpOps) != 14 {
		t.Fatalf("expected 14 OICP operations, got %d", len(st.OicpOps))
	}
	if len(st.Codes) < 30 || st.Codes["603"] != "Unknown EVSE ID" {
		t.Fatalf("unexpected OICP status codes map: 603=%q count=%d", st.Codes["603"], len(st.Codes))
	}
	for _, op := range st.OicpOps {
		if op.Role != "served" {
			continue
		}
		sample := schema.Sample(st.EmpDoc, op.RequestSchema, 0, "required")
		rec := doReq(t, h, http.MethodPost, oicpPath(op), nil, sample)
		if rec.Code != http.StatusOK {
			t.Fatalf("served op %s returned %d: %s", op.Key, rec.Code, rec.Body.String())
		}
		var body any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("served op %s invalid JSON: %v", op.Key, err)
		}
		if errs := schema.Validate(st.EmpDoc, op.ResponseSchema, body, nil); len(errs) > 0 {
			t.Fatalf("served op %s schema validation errors: %v", op.Key, errs)
		}
	}
}

func TestOICPRemoteStartStopCDRAndRefusals(t *testing.T) {
	h, _ := newTestHubject(t, Options{})
	evco := map[string]any{"RemoteIdentification": map[string]any{"EvcoID": "TR-TST-C00000001-1"}}
	wide := map[string]any{"ProviderID": "TRTST", "From": "2020-01-01T00:00:00.000Z", "To": "2099-01-01T00:00:00.000Z"}

	start := decodeObj(t, doReq(t, h, http.MethodPost, oicpStartPath, nil, map[string]any{
		"ProviderID":     "TRTST",
		"EvseID":         "TR*ZES*E10001",
		"Identification": evco,
	}))
	if start["Result"] != true || start["StatusCode"].(map[string]any)["Code"] != "000" {
		t.Fatalf("unexpected start response: %v", start)
	}
	sid := start["SessionID"].(string)

	busy := decodeObj(t, doReq(t, h, http.MethodPost, oicpStartPath, nil, map[string]any{
		"ProviderID":     "TRTST",
		"EvseID":         "TR*ZES*E10001",
		"Identification": evco,
	}))
	if busy["StatusCode"].(map[string]any)["Code"] != "602" {
		t.Fatalf("expected 602 busy, got %v", busy)
	}

	stop := decodeObj(t, doReq(t, h, http.MethodPost, oicpStopPath, nil, map[string]any{
		"SessionID":  sid,
		"ProviderID": "TRTST",
		"EvseID":     "TR*ZES*E10001",
	}))
	if stop["Result"] != true {
		t.Fatalf("expected stop Result=true, got %v", stop)
	}

	cdrs := decodeObj(t, doReq(t, h, http.MethodPost, oicpCDRsPath, nil, wide))
	if int(cdrs["totalElements"].(float64)) != 1 {
		t.Fatalf("expected 1 CDR, got %v", cdrs)
	}

	for evse, wantCode := range map[string]string{
		"TR*ZES*E99999": "603",
		"TR*ZES*E10002": "604",
		"TR*ZES*E10003": "700",
	} {
		resp := decodeObj(t, doReq(t, h, http.MethodPost, oicpStartPath, nil, map[string]any{
			"ProviderID":     "TRTST",
			"EvseID":         evse,
			"Identification": evco,
		}))
		if resp["Result"] != false || resp["StatusCode"].(map[string]any)["Code"] != wantCode {
			t.Fatalf("evse %s: expected code %s, got %v", evse, wantCode, resp)
		}
	}
}

func TestOICPAdminAndReservation(t *testing.T) {
	h, _ := newTestHubject(t, Options{})
	evco := map[string]any{"RemoteIdentification": map[string]any{"EvcoID": "TR-TST-C00000001-1"}}
	resPath := "/reservation/v11/providers/TRTST/reservation-start-request"
	body := map[string]any{"ProviderID": "TRTST", "EvseID": "TR*ZES*E10001", "Identification": evco}
	if first := decodeObj(t, doReq(t, h, http.MethodPost, resPath, nil, body)); first["Result"] != true {
		t.Fatalf("expected reservation true, got %v", first)
	}
	if second := decodeObj(t, doReq(t, h, http.MethodPost, resPath, nil, body)); second["StatusCode"].(map[string]any)["Code"] != "601" {
		t.Fatalf("expected 601 second reservation, got %v", second)
	}

	doReq(t, h, http.MethodPut, "/_mock/evses/TR*ZES*E10001", nil, map[string]any{"out_of_service": true})
	oicpStart := decodeObj(t, doReq(t, h, http.MethodPost, oicpStartPath, nil, body))
	if oicpStart["StatusCode"].(map[string]any)["Code"] != "700" {
		t.Fatalf("expected 700 when out_of_service, got %v", oicpStart)
	}
}

func TestOPCPOperationsAuthErrorInjectionAndWebhooks(t *testing.T) {
	var seenBody []byte
	var seenHeaders http.Header
	rx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeaders = r.Header.Clone()
		seenBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer rx.Close()

	h, st := newTestHubject(t, Options{RequireAuth: true, HTTPClient: rx.Client()})
	if len(st.OpcpOps) != 22 {
		t.Fatalf("expected 22 OPCP operations, got %d", len(st.OpcpOps))
	}

	auth := map[string]string{"Authorization": "Bearer test"}
	if unauth := doReq(t, h, st.OpcpOps[0].Method, opcpPath(st.OpcpOps[0]), nil, nil); unauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer, got %d", unauth.Code)
	}

	checked := 0
	for _, op := range st.OpcpOps {
		if op.Service != "webhooks" {
			rec := doReq(t, h, op.Method, opcpPath(op), auth, nil)
			if rec.Code < 200 || rec.Code >= 300 {
				t.Fatalf("OPCP %s expected 2xx, got %d: %s", op.OperationID, rec.Code, rec.Body.String())
			}
		}
		for codeStr := range op.Responses {
			if strings.HasPrefix(codeStr, "2") {
				continue
			}
			status := 502
			if codeStr != "5XX" {
				var parsed int
				if err := json.Unmarshal([]byte(codeStr), &parsed); err == nil {
					status = parsed
				}
			}
			doReq(t, h, http.MethodDelete, "/_mock/rules", nil, nil)
			doReq(t, h, http.MethodPost, "/_mock/rules", nil, map[string]any{
				"operation": op.OperationID,
				"do":        map[string]any{"http_status": status},
				"times":     1,
			})
			rec := doReq(t, h, op.Method, opcpPath(op), auth, nil)
			if rec.Code != status {
				t.Fatalf("OPCP %s declared error %s: expected %d, got %d", op.OperationID, codeStr, status, rec.Code)
			}
			checked++
		}
	}
	if checked < 100 {
		t.Fatalf("expected >=100 declared OPCP error codes, checked %d", checked)
	}

	created := decodeObj(t, doReq(t, h, http.MethodPost, "/v1/webhook/endpoints", auth, map[string]any{
		"url":           rx.URL + "/hooks",
		"enabledEvents": []string{"root.cert.added"},
	}))
	epID := created["id"].(string)
	secret := decodeObj(t, doReq(t, h, http.MethodGet, "/_mock/webhooks/"+epID+"/secret", nil, nil))["secret"].(string)

	emit := decodeObj(t, doReq(t, h, http.MethodPost, "/_mock/webhooks/"+epID+"/emit", nil, map[string]any{
		"event_type": "root.cert.added",
		"payload": map[string]any{
			"rootCertificateId": "0b6e9c7e-0000-4000-8000-000000000001",
			"distinguishedName": "CN=x",
			"commonName":        "x",
			"rootType":          "MO",
		},
	}))
	if int(emit["status"].(float64)) != 200 {
		t.Fatalf("expected webhook emit 200, got %v", emit)
	}
	sig := seenHeaders.Get("X-Hubject-Signature")
	if !VerifyWebhook(secret, seenBody, sig) || VerifyWebhook("wrong-secret", seenBody, sig) {
		t.Fatalf("webhook signature verification mismatch: sig=%q", sig)
	}
}

func TestHubjectDrivenOperations(t *testing.T) {
	emsp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "authorize") {
			_, _ = w.Write([]byte(`{"AuthorizationStatus":"Authorized","StatusCode":{"Code":"000"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"Result":true,"StatusCode":{"Code":"000"}}`))
	}))
	defer emsp.Close()

	h, _ := newTestHubject(t, Options{HTTPClient: emsp.Client()})
	for _, key := range []string{"authorize-start", "authorize-stop", "cdr-push", "reservation-stop", "charging-notifications"} {
		out := decodeObj(t, doReq(t, h, http.MethodPost, "/_mock/drive/"+key, nil, map[string]any{"target": emsp.URL}))
		if out["request_valid"] != true || out["response_valid"] != true || int(out["status"].(float64)) != 200 {
			t.Fatalf("driven %s failed: %v", key, out)
		}
	}
}

func TestHubjectWebhookCRUDAndAUP(t *testing.T) {
	h, _ := newTestHubject(t, Options{RequireAuth: true, EnforceAUP: true})
	auth := map[string]string{"Authorization": "Bearer test-token"}

	// Missing auth returns 401
	if rec := doReq(t, h, http.MethodGet, "/v1/webhook/endpoints", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d", rec.Code)
	}

	// Create, list, get, update, delete webhook endpoint
	created := decodeObj(t, doReq(t, h, http.MethodPost, "/v1/webhook/endpoints", auth, map[string]any{
		"url":           "https://example.invalid/hook",
		"enabledEvents": []string{"root.cert.added"},
	}))
	epID := created["id"].(string)

	if rec := doReq(t, h, http.MethodGet, "/v1/webhook/endpoints", auth, nil); rec.Code != http.StatusOK {
		t.Fatalf("list endpoints status=%d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodGet, "/v1/webhook/endpoints/"+epID, auth, nil); rec.Code != http.StatusOK {
		t.Fatalf("get endpoint status=%d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodPut, "/v1/webhook/endpoints/"+epID, auth, map[string]any{"description": "updated"}); rec.Code != http.StatusOK {
		t.Fatalf("update endpoint status=%d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodDelete, "/v1/webhook/endpoints/"+epID, auth, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete endpoint status=%d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodGet, "/v1/webhook/endpoints/missing", auth, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing endpoint, got %d", rec.Code)
	}

	// EnforceAUP triggers 429 after limit exceeded
	hAUP, stAUP := newTestHubject(t, Options{EnforceAUP: true})
	stAUP.Limits["AuthorizeRemoteStart"] = 1
	body := map[string]any{
		"ProviderID":     "TRTST",
		"EvseID":         "TR*ZES*E10001",
		"Identification": map[string]any{"RemoteIdentification": map[string]any{"EvcoID": "TR-TST-C00000001-1"}},
	}
	if rec := doReq(t, hAUP, http.MethodPost, oicpStartPath, nil, body); rec.Code != http.StatusOK {
		t.Fatalf("first AUP call status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(t, hAUP, http.MethodPost, oicpStartPath, nil, body); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on AUP limit exceeded, got %d", rec.Code)
	}
}
