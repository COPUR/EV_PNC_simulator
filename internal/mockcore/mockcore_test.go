package mockcore

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/COPUR/EV_PNC_simulator/internal/inject"
)

func TestRecordFinishAndLogLimit(t *testing.T) {
	m := New("test-mock")
	req := httptest.NewRequest(http.MethodPost, "/v1/op?foo=bar", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("X-Hubject-Signature", "sig123")
	req.Header.Set("X-Trace", "trace-1")
	req.Header.Set("User-Agent", "ignored")

	rule := &inject.Rule{ID: "r1"}
	idx := m.Record(req, "opOne", map[string]string{"id": "42"}, map[string]any{"k": "v"}, rule)
	if idx != 0 {
		t.Fatalf("idx = %d, want 0", idx)
	}
	m.Finish(idx, http.StatusCreated, []byte(`{"ok":true}`))

	if m.log[0].Headers["authorization"] != "***" || m.log[0].Headers["x-hubject-signature"] != "***" {
		t.Fatalf("expected masked sensitive headers, got %#v", m.log[0].Headers)
	}
	if m.log[0].Headers["x-trace"] != "trace-1" {
		t.Fatalf("expected x-trace header, got %#v", m.log[0].Headers)
	}
	if _, exists := m.log[0].Headers["user-agent"]; exists {
		t.Fatal("expected user-agent to be skipped")
	}
	if m.log[0].Rule == nil || *m.log[0].Rule != "r1" || m.log[0].Status != http.StatusCreated {
		t.Fatalf("unexpected log entry %#v", m.log[0])
	}

	for i := 0; i < logLimit+5; i++ {
		m.Record(req, "bulk", nil, nil, nil)
	}
	if len(m.log) != logLimit {
		t.Fatalf("len(log) = %d, want %d", len(m.log), logLimit)
	}
}

func TestPreResponseRules(t *testing.T) {
	if handled, _, _, _ := PreResponse(nil); handled {
		t.Fatal("nil rule should not be handled")
	}

	handled, status, hdrs, body := PreResponse(&inject.Rule{
		Do: map[string]any{
			"delay_ms":   1,
			"rate_limit": map[string]any{"retry_after_s": float64(7)},
		},
	})
	if !handled || status != http.StatusTooManyRequests || hdrs["Retry-After"] != "7" {
		t.Fatalf("unexpected rate_limit response: handled=%v status=%d hdrs=%#v body=%#v", handled, status, hdrs, body)
	}

	handled, status, hdrs, body = PreResponse(&inject.Rule{
		Do: map[string]any{
			"http_status": int64(503),
			"headers":     map[string]any{"X-Fault": "yes"},
		},
	})
	if !handled || status != http.StatusServiceUnavailable || hdrs["X-Fault"] != "yes" || body == nil {
		t.Fatalf("unexpected http_status response: handled=%v status=%d hdrs=%#v body=%#v", handled, status, hdrs, body)
	}

	if handled, _, _, _ := PreResponse(&inject.Rule{Do: map[string]any{}}); handled {
		t.Fatal("empty rule should not be handled")
	}
}

func TestMountAdminEndpoints(t *testing.T) {
	m := New("cpo")
	mux := http.NewServeMux()
	resetCalled := false
	MountAdmin(
		mux,
		m,
		func() map[string]bool { return map[string]bool{"authorize": true} },
		func() map[string]any { return map[string]any{"version": "2.2.1"} },
		func() { resetCalled = true },
	)

	// Health
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_mock/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d", rec.Code)
	}

	// Invalid rule JSON -> 422
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/_mock/rules", bytes.NewBufferString("{bad")))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid json status = %d", rec.Code)
	}

	// Unknown operation -> 422
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/_mock/rules", bytes.NewBufferString(`{"operation":"unknown","do":{"http_status":500}}`)))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown op status = %d", rec.Code)
	}

	// Valid rule -> 201
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/_mock/rules", bytes.NewBufferString(`{"operation":"authorize","do":{"http_status":502}}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create rule status = %d body=%s", rec.Code, rec.Body.String())
	}
	var created inject.Rule
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("decode created rule failed: %v body=%s", err, rec.Body.String())
	}

	// List rules
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_mock/rules", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list rules status = %d", rec.Code)
	}

	// Delete missing rule -> 404, existing -> 204
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/_mock/rules/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing rule status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/_mock/rules/"+created.ID, nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete existing rule status = %d", rec.Code)
	}

	// Clear rules
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/_mock/rules", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("clear rules status = %d", rec.Code)
	}

	// Requests log & filter
	m.Record(httptest.NewRequest(http.MethodGet, "/ocpi", nil), "authorize", nil, nil, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_mock/requests?operation=authorize", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("get requests status = %d", rec.Code)
	}
	var entries []LogEntry
	if err := json.Unmarshal(rec.Body.Bytes(), &entries); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected requests log: %v %#v", err, entries)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/_mock/requests", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete requests status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_mock/requests", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "[]" {
		t.Fatalf("expected empty array, got %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/_mock/reset", nil))
	if rec.Code != http.StatusNoContent || !resetCalled {
		t.Fatalf("reset status = %d resetCalled=%v", rec.Code, resetCalled)
	}
}
