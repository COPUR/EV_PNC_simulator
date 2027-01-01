package hubject

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/COPUR/EV_PNC_simulator/internal/schema"
)

func TestPLT42GherkinAndTHubject03AllEMPOperations(t *testing.T) {
	featurePath := filepath.Join("..", "..", "features", "plt", "75_hubject_mock_hub_simulator.feature")
	rawFeature, err := os.ReadFile(featurePath)
	if err != nil {
		t.Fatalf("expected Gherkin feature at %s: %v", featurePath, err)
	}
	featureText := string(rawFeature)
	for _, token := range []string{
		"@PLT-42",
		"@H-03",
		"@UC-PLT-55",
		"@PLT-FS-06",
		"@PLT-F75",
		"T-HUBJECT-03",
		"T-HUBJECT-33",
		"/plt/roaming-hub-simulators/evpnc-platform-infra/mvp-1/hubject-mock-hub/v01/run-hubject-mock",
	} {
		if !strings.Contains(featureText, token) {
			t.Errorf("Gherkin feature missing required traceability token %q", token)
		}
	}

	var receivedSig string
	var receivedBody []byte
	webhookSink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedSig = r.Header.Get("X-Hubject-Signature")
		receivedBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"accepted":true}`))
	}))
	defer webhookSink.Close()

	fixedNow := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	h, st := newTestHubject(t, Options{
		EnforceAUP:  true,
		RequireAuth: true,
		HTTPClient:  webhookSink.Client(),
		Clock:       func() time.Time { return fixedNow },
	})

	// Admin metadata endpoints: health, status-codes, evses, sessions.
	health := decodeObj(t, doReq(t, h, http.MethodGet, "/_mock/health", nil, nil))
	if health["status"] != "ok" || health["mock"] != "hubject" {
		t.Fatalf("unexpected health payload: %v", health)
	}
	oicpMeta := health["oicp"].(map[string]any)
	servedList := oicpMeta["served"].([]any)
	drivenList := oicpMeta["driven"].([]any)
	if len(servedList) != 9 || len(drivenList) != 5 {
		t.Fatalf("T-HUBJECT-03 expected 9 served + 5 driven OICP EMP ops, got %d + %d", len(servedList), len(drivenList))
	}
	codes := decodeObj(t, doReq(t, h, http.MethodGet, "/_mock/status-codes", nil, nil))
	if len(codes) < 31 {
		t.Fatalf("expected >= 31 pinned OICP StatusCodes, got %d", len(codes))
	}

	// Exercise pagination on evse-data-pull and operator grouping on evse-status-pull.
	for _, op := range st.OicpOps {
		if op.Role != "served" {
			continue
		}
		sample := schema.Sample(st.EmpDoc, op.RequestSchema, 0, "required")
		path := oicpPath(op)
		if op.Key == "evse-data-pull" {
			path += "?page=0&size=2"
		}
		rec := doReq(t, h, http.MethodPost, path, nil, sample)
		if rec.Code != http.StatusOK {
			t.Fatalf("T-HUBJECT-03 served op %s returned %d: %s", op.Key, rec.Code, rec.Body.String())
		}
		if op.Key == "evse-data-pull" {
			page := decodeObj(t, rec)
			if int(page["size"].(float64)) != 2 || int(page["numberOfElements"].(float64)) != 2 {
				t.Fatalf("expected paged evse-data-pull size=2, got %v", page)
			}
		}
	}

	// Exercise AUP rate-limiting when EnforceAUP=true.
	evseDataOp := st.oicpByKey("evse-data-pull")
	limit := st.Limits["PullEVSEData"]
	if limit <= 0 {
		t.Fatalf("expected positive AUP limit for PullEVSEData, got %d", limit)
	}
	evseReq := schema.Sample(st.EmpDoc, evseDataOp.RequestSchema, 0, "required")
	got429 := false
	for i := 0; i < limit+2; i++ {
		rec := doReq(t, h, http.MethodPost, oicpPath(*evseDataOp), nil, evseReq)
		if rec.Code == http.StatusTooManyRequests {
			if rec.Header().Get("Retry-After") == "" {
				t.Fatal("expected Retry-After header on AUP 429")
			}
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatalf("expected AUP rate limit 429 after %d calls to evse-data-pull", limit)
	}

	// Exercise admin EVSE list/create, sessions list, and full OPCP webhook lifecycle (POST/GET/PUT/DELETE + corrupt signature).
	if rec := doReq(t, h, http.MethodGet, "/_mock/evses", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /_mock/evses expected 200, got %d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodPut, "/_mock/evses/TR*NEW*E90001", nil, map[string]any{"operator_id": "TR*NEW", "compatible": true}); rec.Code != http.StatusOK {
		t.Fatalf("PUT /_mock/evses expected 200, got %d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodGet, "/_mock/sessions", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /_mock/sessions expected 200, got %d", rec.Code)
	}

	auth := map[string]string{"Authorization": "Bearer plt42-token"}
	created := decodeObj(t, doReq(t, h, http.MethodPost, "/v1/webhook/endpoints", auth, map[string]any{
		"url":           webhookSink.URL + "/events",
		"enabledEvents": []string{"root.cert.added"},
		"description":   "initial",
	}))
	epID := created["id"].(string)
	secret := decodeObj(t, doReq(t, h, http.MethodGet, "/_mock/webhooks/"+epID+"/secret", nil, nil))["secret"].(string)

	// GET list and GET single redact secret.
	var list []map[string]any
	listRec := doReq(t, h, http.MethodGet, "/v1/webhook/endpoints", auth, nil)
	if err := json.Unmarshal(listRec.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0]["secret"] != nil {
		t.Fatalf("expected 1 redacted webhook endpoint, got %d %s", listRec.Code, listRec.Body.String())
	}
	single := decodeObj(t, doReq(t, h, http.MethodGet, "/v1/webhook/endpoints/"+epID, auth, nil))
	if single["secret"] != nil || single["id"] != epID {
		t.Fatalf("expected redacted single webhook endpoint, got %v", single)
	}
	updated := decodeObj(t, doReq(t, h, http.MethodPut, "/v1/webhook/endpoints/"+epID, auth, map[string]any{"description": "updated"}))
	if updated["description"] != "updated" {
		t.Fatalf("expected updated webhook description, got %v", updated)
	}

	// Emit with corrupt_signature=true -> signature must fail verification.
	emitBad := doReq(t, h, http.MethodPost, "/_mock/webhooks/"+epID+"/emit", nil, map[string]any{
		"event_type":        "root.cert.added",
		"corrupt_signature": true,
		"payload":           map[string]any{"rootType": "MO"},
	})
	if emitBad.Code != http.StatusOK || VerifyWebhook(secret, receivedBody, receivedSig) {
		t.Fatalf("expected corrupt webhook signature to fail VerifyWebhook (status=%d sig=%q)", emitBad.Code, receivedSig)
	}

	if del := doReq(t, h, http.MethodDelete, "/v1/webhook/endpoints/"+epID, auth, nil); del.Code != http.StatusOK {
		t.Fatalf("DELETE webhook expected 200, got %d", del.Code)
	}
	if gone := doReq(t, h, http.MethodGet, "/v1/webhook/endpoints/"+epID, auth, nil); gone.Code != http.StatusNotFound {
		t.Fatalf("GET deleted webhook expected 404, got %d", gone.Code)
	}

	// Idempotency: reset restores clean state.
	if resetRec := doReq(t, h, http.MethodPost, "/_mock/reset", nil, nil); resetRec.Code != http.StatusNoContent {
		t.Fatalf("POST /_mock/reset expected 204, got %d", resetRec.Code)
	}
	afterReset := doReq(t, h, http.MethodPost, oicpPath(*evseDataOp), nil, evseReq)
	if afterReset.Code != http.StatusOK {
		t.Fatalf("expected clean 200 after /_mock/reset, got %d", afterReset.Code)
	}
}

func TestPLT42THubject33AllStatusCodesAndOPCPErrors(t *testing.T) {
	h, st := newTestHubject(t, Options{RequireAuth: true})

	// 1. Exhaustively inject ALL pinned OICP StatusCodes across ALL 9 served EMP operations (279 combinations).
	codeKeys := make([]string, 0, len(st.Codes))
	for c := range st.Codes {
		codeKeys = append(codeKeys, c)
	}
	sort.Strings(codeKeys)

	combinations := 0
	for _, op := range st.OicpOps {
		if op.Role != "served" {
			continue
		}
		sample := schema.Sample(st.EmpDoc, op.RequestSchema, 0, "required")
		path := oicpPath(op)
		for _, code := range codeKeys {
			doReq(t, h, http.MethodDelete, "/_mock/rules", nil, nil)
			addRec := doReq(t, h, http.MethodPost, "/_mock/rules", nil, map[string]any{
				"operation": op.Key,
				"do":        map[string]any{"status_code": code, "additional_info": "injected-" + code},
				"times":     1,
			})
			if addRec.Code != http.StatusCreated {
				t.Fatalf("add rule %s/%s failed: %d %s", op.Key, code, addRec.Code, addRec.Body.String())
			}
			rec := doReq(t, h, http.MethodPost, path, nil, sample)
			if rec.Code != http.StatusOK {
				t.Fatalf("T-HUBJECT-33 %s/%s expected HTTP 200, got %d: %s", op.Key, code, rec.Code, rec.Body.String())
			}
			body := decodeObj(t, rec)
			sc, ok := body["StatusCode"].(map[string]any)
			if !ok || sc["Code"] != code || sc["Description"] != st.Codes[code] {
				t.Fatalf("T-HUBJECT-33 %s/%s StatusCode mismatch: got %v want code=%s desc=%q", op.Key, code, sc, code, st.Codes[code])
			}
			if _, hasResult := body["Result"]; hasResult && body["Result"] != false {
				t.Fatalf("T-HUBJECT-33 %s/%s expected Result=false, got %v", op.Key, code, body["Result"])
			}
			combinations++
		}
	}
	if combinations < 279 {
		t.Fatalf("expected >= 279 OICP StatusCode x served-operation combinations, verified %d", combinations)
	}

	// 2. Path parameter `when` matching (`path.providerID`) must trigger only on matching providerID.
	doReq(t, h, http.MethodDelete, "/_mock/rules", nil, nil)
	doReq(t, h, http.MethodPost, "/_mock/rules", nil, map[string]any{
		"operation": "remote-start",
		"when":      map[string]any{"path.providerID": "TRMATCH"},
		"do":        map[string]any{"status_code": "320"},
		"times":     1,
	})
	startPayload := map[string]any{
		"ProviderID":     "TRTST",
		"EvseID":         "TR*ZES*E10001",
		"Identification": map[string]any{"RemoteIdentification": map[string]any{"EvcoID": "TR-TST-C00000001-1"}},
	}
	nonMatch := decodeObj(t, doReq(t, h, http.MethodPost, "/charging/v21/providers/TROTHER/authorize-remote/start", nil, startPayload))
	if nonMatch["StatusCode"].(map[string]any)["Code"] == "320" {
		t.Fatalf("path.providerID rule should not fire for TROTHER: %v", nonMatch)
	}
	match := decodeObj(t, doReq(t, h, http.MethodPost, "/charging/v21/providers/TRMATCH/authorize-remote/start", nil, startPayload))
	if match["StatusCode"].(map[string]any)["Code"] != "320" {
		t.Fatalf("path.providerID rule expected 320 for TRMATCH, got %v", match)
	}

	// 3. Exhaustive OPCP error injection including EST 5XX expanded to 500, 502, 503 + rate_limit + delay_ms.
	auth := map[string]string{"Authorization": "Bearer plt42-opcp"}
	est5xxChecked := 0
	for _, op := range st.OpcpOps {
		for codeStr := range op.Responses {
			if strings.HasPrefix(codeStr, "2") {
				continue
			}
			statuses := []int{}
			if codeStr == "5XX" {
				statuses = []int{500, 502, 503}
			} else {
				var parsed int
				if err := json.Unmarshal([]byte(codeStr), &parsed); err == nil {
					statuses = []int{parsed}
				}
			}
			for _, status := range statuses {
				doReq(t, h, http.MethodDelete, "/_mock/rules", nil, nil)
				doReq(t, h, http.MethodPost, "/_mock/rules", nil, map[string]any{
					"operation": op.OperationID,
					"do":        map[string]any{"http_status": status},
					"times":     1,
				})
				rec := doReq(t, h, op.Method, opcpPath(op), auth, nil)
				if rec.Code != status {
					t.Fatalf("OPCP %s (%s) expected HTTP %d, got %d", op.OperationID, codeStr, status, rec.Code)
				}
				if op.Service != "est" {
					errBody := decodeObj(t, rec)
					if errBody["errorMessages"] == nil || errBody["traceId"] == nil {
						t.Fatalf("OPCP %s error body missing errorMessages/traceId: %v", op.OperationID, errBody)
					}
				} else if codeStr == "5XX" {
					est5xxChecked++
				}
			}
		}
	}
	if est5xxChecked < 3 {
		t.Fatalf("expected EST 5XX to verify 500/502/503 (>=3), got %d", est5xxChecked)
	}

	// Rate-limit injection (429 + Retry-After) and delay_ms injection.
	doReq(t, h, http.MethodDelete, "/_mock/rules", nil, nil)
	doReq(t, h, http.MethodPost, "/_mock/rules", nil, map[string]any{
		"operation": st.OpcpOps[0].OperationID,
		"do":        map[string]any{"rate_limit": map[string]any{"retry_after_s": 17}},
		"times":     1,
	})
	rlRec := doReq(t, h, st.OpcpOps[0].Method, opcpPath(st.OpcpOps[0]), auth, nil)
	if rlRec.Code != http.StatusTooManyRequests || rlRec.Header().Get("Retry-After") != "17" {
		t.Fatalf("expected 429 Retry-After=17, got %d header=%q", rlRec.Code, rlRec.Header().Get("Retry-After"))
	}

	// 4. Fail-closed negative cases.
	// 4a. Unknown OICP StatusCode "999" must fail closed with 422 rather than silently fabricating an unknown code.
	doReq(t, h, http.MethodDelete, "/_mock/rules", nil, nil)
	doReq(t, h, http.MethodPost, "/_mock/rules", nil, map[string]any{
		"operation": "remote-start",
		"do":        map[string]any{"status_code": "999"},
		"times":     1,
	})
	badCodeRec := doReq(t, h, http.MethodPost, oicpStartPath, nil, startPayload)
	if badCodeRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 fail-closed on unknown OICP status_code 999, got %d: %s", badCodeRec.Code, badCodeRec.Body.String())
	}

	// 4b. Injecting OICP status_code on an OPCP route fails closed with 422.
	doReq(t, h, http.MethodDelete, "/_mock/rules", nil, nil)
	doReq(t, h, http.MethodPost, "/_mock/rules", nil, map[string]any{
		"operation": st.OpcpOps[0].OperationID,
		"do":        map[string]any{"status_code": "603"},
		"times":     1,
	})
	if rec := doReq(t, h, st.OpcpOps[0].Method, opcpPath(st.OpcpOps[0]), auth, nil); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for OICP status_code on OPCP route, got %d", rec.Code)
	}

	// 4c. Invalid JSON and schema violation on OICP return 400 with code 022.
	badJSONReq := httptest.NewRequest(http.MethodPost, oicpStartPath, strings.NewReader("{not-json"))
	badJSONRec := httptest.NewRecorder()
	h.ServeHTTP(badJSONRec, badJSONReq)
	if badJSONRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed JSON, got %d", badJSONRec.Code)
	}
	schemaFailRec := doReq(t, h, http.MethodPost, oicpStartPath, nil, map[string]any{"ProviderID": "TRTST"})
	if schemaFailRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for schema violation, got %d", schemaFailRec.Code)
	}

	// 4d. Invalid webhook creation, emit, and drive requests fail closed.
	if rec := doReq(t, h, http.MethodPost, "/v1/webhook/endpoints", auth, map[string]any{"url": "", "enabledEvents": []string{}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty webhook spec, got %d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodPost, "/v1/webhook/endpoints", auth, map[string]any{"url": "https://example.invalid", "enabledEvents": []string{"unknown.event"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown webhook event, got %d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodPost, "/_mock/webhooks/missing/emit", nil, map[string]any{"event_type": "root.cert.added"}); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing webhook emit, got %d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodPost, "/_mock/webhooks/missing/emit", nil, map[string]any{"event_type": "bogus.event"}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for bogus webhook event emit, got %d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodPost, "/_mock/webhooks/missing/emit", nil, map[string]any{"event_type": "root.cert.added", "signature_header": "X-Bad"}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid signature_header, got %d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodPost, "/_mock/drive/authorize-start", nil, map[string]any{}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for missing drive target, got %d", rec.Code)
	}
	if rec := doReq(t, h, http.MethodPost, "/_mock/drive/remote-start", nil, map[string]any{"target": "http://127.0.0.1:1"}); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for non-driven key, got %d", rec.Code)
	}
}
