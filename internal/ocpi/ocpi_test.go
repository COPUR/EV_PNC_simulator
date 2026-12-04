package ocpi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEnvelopeHeadersTokensAndMissingHeaders(t *testing.T) {
	env := Envelope(map[string]string{"id": "1"}, OK, "success")
	if env["status_code"] != OK || env["status_message"] != "success" || env["data"] == nil || env["timestamp"] == "" {
		t.Fatalf("unexpected envelope: %#v", env)
	}

	encoded := EncodeToken("abc-123")
	decoded, ok := DecodeToken(encoded)
	if !ok || decoded != "abc-123" {
		t.Fatalf("DecodeToken(%q) = (%q, %v)", encoded, decoded, ok)
	}
	if _, ok := DecodeToken("Bearer abc"); ok {
		t.Fatal("expected non-Token prefix to fail")
	}
	if _, ok := DecodeToken("Token !!!invalid!!!"); ok {
		t.Fatal("expected invalid base64 to fail")
	}

	req := httptest.NewRequest(http.MethodGet, "/ocpi", nil)
	req.Header.Set("X-Request-ID", "req-1")
	req.Header.Set("X-Correlation-ID", "corr-1")
	hdrs := EchoTracingHeaders(req, map[string]string{"Content-Type": "application/json"})
	if hdrs["X-Request-ID"] != "req-1" || hdrs["X-Correlation-ID"] != "corr-1" || hdrs["Content-Type"] != "application/json" {
		t.Fatalf("unexpected echoed headers: %#v", hdrs)
	}

	missing := MissingHeaders(req, RoutingAndTracingHeaders)
	if len(missing) != 4 {
		t.Fatalf("missing = %v, want 4 missing headers", missing)
	}
}

func TestWindowFilteringAndErrors(t *testing.T) {
	rows := []map[string]any{
		{"id": "old", "last_updated": "2026-01-01T00:00:00Z"},
		{"id": "mid", "last_updated": "2026-01-02T12:00:00Z"},
		{"id": "bad", "last_updated": "not-a-date"},
	}

	req := httptest.NewRequest(http.MethodGet, "/sessions?date_from=2026-01-02T00:00:00Z&date_to=2026-01-03T00:00:00Z", nil)
	got, errMsg := Window(req, rows, 48*time.Hour)
	if errMsg != "" || len(got) != 1 || got[0]["id"] != "mid" {
		t.Fatalf("Window got=%#v err=%q", got, errMsg)
	}

	badFrom := httptest.NewRequest(http.MethodGet, "/sessions?date_from=bad", nil)
	if _, errMsg := Window(badFrom, rows, 0); errMsg == "" {
		t.Fatal("expected invalid date_from error")
	}

	badTo := httptest.NewRequest(http.MethodGet, "/sessions?date_to=bad", nil)
	if _, errMsg := Window(badTo, rows, 0); errMsg == "" {
		t.Fatal("expected invalid date_to error")
	}

	tooLong := httptest.NewRequest(http.MethodGet, "/sessions?date_from=2026-01-01T00:00:00Z&date_to=2026-01-05T00:00:00Z", nil)
	if _, errMsg := Window(tooLong, rows, 24*time.Hour); !strings.Contains(errMsg, "longer") {
		t.Fatalf("expected maxRange error, got %q", errMsg)
	}
}

func TestPaginate(t *testing.T) {
	rows := []map[string]any{{"id": 1}, {"id": 2}, {"id": 3}}
	req := httptest.NewRequest(http.MethodGet, "/ocpi/2.2.1/cdrs?offset=1&limit=1", nil)
	chunk, hdrs, err := Paginate(req, rows, 10)
	if err != nil || len(chunk) != 1 || chunk[0]["id"] != 2 {
		t.Fatalf("Paginate chunk=%#v err=%v", chunk, err)
	}
	if hdrs["X-Total-Count"] != "3" || hdrs["X-Limit"] != "1" || !strings.Contains(hdrs["Link"], "offset=2") {
		t.Fatalf("unexpected pagination headers: %#v", hdrs)
	}

	// Clamp offset past end and limit < 1 / > maxLimit
	reqEnd := httptest.NewRequest(http.MethodGet, "/ocpi/2.2.1/cdrs?offset=99&limit=0", nil)
	chunkEnd, hdrsEnd, err := Paginate(reqEnd, rows, 2)
	if err != nil || len(chunkEnd) != 0 || hdrsEnd["X-Limit"] != "1" || hdrsEnd["Link"] != "" {
		t.Fatalf("Paginate end chunk=%#v hdrs=%#v err=%v", chunkEnd, hdrsEnd, err)
	}

	reqMax := httptest.NewRequest(http.MethodGet, "/ocpi/2.2.1/cdrs?limit=50", nil)
	_, hdrsMax, err := Paginate(reqMax, rows, 2)
	if err != nil || hdrsMax["X-Limit"] != "2" {
		t.Fatalf("Paginate max clamp hdrs=%#v err=%v", hdrsMax, err)
	}

	if _, _, err := Paginate(httptest.NewRequest(http.MethodGet, "/x?offset=abc", nil), rows, 10); err == nil {
		t.Fatal("expected error for invalid offset")
	}
	if _, _, err := Paginate(httptest.NewRequest(http.MethodGet, "/x?limit=abc", nil), rows, 10); err == nil {
		t.Fatal("expected error for invalid limit")
	}
}
