package mockcore

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/COPUR/EV_PNC_simulator/internal/inject"
)

func TestMockRecordFinishAndPreResponse(t *testing.T) {
	m := New("sim-test")
	req := httptest.NewRequest(http.MethodPost, "/op?foo=bar", nil)
	req.Header.Set("Authorization", "secret-token")
	req.Header.Set("X-Request-Id", "req-1")
	req.Header.Set("Host", "ignored.local")

	idx := m.Record(req, "auth", map[string]string{"id": "1"}, map[string]any{"ok": true}, &inject.Rule{ID: "r1"})
	if idx != 0 {
		t.Fatalf("got idx=%d, want 0", idx)
	}
	m.Finish(idx, http.StatusOK, []byte(`{"status":"ok"}`))
	if m.log[0].Headers["authorization"] != "***" || m.log[0].Headers["x-request-id"] != "req-1" {
		t.Fatalf("unexpected masked/kept headers: %+v", m.log[0].Headers)
	}
	if _, exists := m.log[0].Headers["host"]; exists {
		t.Fatalf("expected host header to be skipped")
	}
	if m.log[0].Status != http.StatusOK || *m.log[0].Rule != "r1" {
		t.Fatalf("unexpected log entry: %+v", m.log[0])
	}

	if handled, _, _, _ := PreResponse(nil); handled {
		t.Fatalf("nil rule should not be handled")
	}
	if handled, code, hdrs, _ := PreResponse(&inject.Rule{Do: map[string]any{"rate_limit": map[string]any{"retry_after_s": 5}}}); !handled || code != 429 || hdrs["Retry-After"] != "5" {
		t.Fatalf("unexpected rate_limit response: handled=%v code=%d hdrs=%v", handled, code, hdrs)
	}
	if handled, code, hdrs, body := PreResponse(&inject.Rule{Do: map[string]any{"delay_ms": 1, "http_status": 503, "headers": map[string]any{"X-Fail": "yes"}}}); !handled || code != 503 || hdrs["X-Fail"] != "yes" || body == nil {
		t.Fatalf("unexpected http_status response: handled=%v code=%d hdrs=%v body=%v", handled, code, hdrs, body)
	}
	if handled, _, _, _ := PreResponse(&inject.Rule{Do: map[string]any{}}); handled {
		t.Fatalf("empty Do should not be handled")
	}
}

func TestMountAdminEndpoints(t *testing.T) {
	m := New("admin-test")
	mux := http.NewServeMux()
	resetCalled := false
	MountAdmin(
		mux,
		m,
		func() map[string]bool { return map[string]bool{"opA": true} },
		func() map[string]any { return map[string]any{"version": "1"} },
		func() { resetCalled = true },
	)

	// GET /_mock/health
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_mock/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health status=%d", rec.Code)
	}

	// POST /_mock/rules invalid JSON -> 422
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/_mock/rules", bytes.NewBufferString("{")))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid json status=%d", rec.Code)
	}

	// POST /_mock/rules unknown op -> 422
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/_mock/rules", bytes.NewBufferString(`{"operation":"bad","do":{"http_status":500}}`)))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown op status=%d", rec.Code)
	}

	// POST /_mock/rules valid -> 201
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/_mock/rules", bytes.NewBufferString(`{"operation":"opA","do":{"http_status":502}}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid rule status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created inject.Rule
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal rule: %v", err)
	}

	// GET /_mock/rules
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_mock/rules", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list rules status=%d", rec.Code)
	}

	// DELETE /_mock/rules/{id} -> 204 then 404
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/_mock/rules/"+created.ID, nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete rule status=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/_mock/rules/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing rule status=%d", rec.Code)
	}

	// Record requests and filter via GET /_mock/requests
	m.Record(httptest.NewRequest(http.MethodGet, "/a", nil), "opA", nil, nil, nil)
	m.Record(httptest.NewRequest(http.MethodGet, "/b", nil), "opB", nil, nil, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_mock/requests?operation=opA", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("get requests status=%d", rec.Code)
	}
	var entries []LogEntry
	if err := json.Unmarshal(rec.Body.Bytes(), &entries); err != nil || len(entries) != 1 {
		t.Fatalf("filtered entries = %v, err=%v", entries, err)
	}

	// DELETE /_mock/requests & DELETE /_mock/rules & POST /_mock/reset
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/_mock/requests", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete requests status=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/_mock/rules", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete rules status=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/_mock/reset", nil))
	if rec.Code != http.StatusNoContent || !resetCalled {
		t.Fatalf("reset status=%d resetCalled=%v", rec.Code, resetCalled)
	}
}
