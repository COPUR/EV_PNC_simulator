package ocpi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEnvelopeTokenHeadersAndTracing(t *testing.T) {
	env := Envelope(map[string]any{"k": "v"}, OK, "ok")
	if env["status_code"] != OK || env["status_message"] != "ok" || env["data"] == nil || env["timestamp"] == "" {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	hdr := EncodeToken("abc-123")
	if raw, ok := DecodeToken(hdr); !ok || raw != "abc-123" {
		t.Fatalf("DecodeToken(%q) = %q, %v", hdr, raw, ok)
	}
	if _, ok := DecodeToken("Bearer xyz"); ok {
		t.Fatalf("expected false for non-Token prefix")
	}
	if _, ok := DecodeToken("Token !!!notbase64!!!"); ok {
		t.Fatalf("expected false for invalid base64")
	}

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Header.Set("X-Request-ID", "req-9")
	out := EchoTracingHeaders(req, map[string]string{"X-Extra": "1"})
	if out["X-Request-ID"] != "req-9" || out["X-Extra"] != "1" {
		t.Fatalf("unexpected tracing headers: %+v", out)
	}

	missing := MissingHeaders(req, []string{"x-request-id", "x-correlation-id"})
	if len(missing) != 1 || missing[0] != "x-correlation-id" {
		t.Fatalf("unexpected missing headers: %+v", missing)
	}
}

func TestWindowAndPaginate(t *testing.T) {
	rows := []map[string]any{
		{"id": "1", "last_updated": "2026-11-01T10:00:00Z"},
		{"id": "2", "last_updated": "2026-11-02T10:00:00Z"},
		{"id": "3", "last_updated": "2026-11-03T10:00:00"},
		{"id": "bad", "last_updated": "not-a-date"},
	}

	req := httptest.NewRequest(http.MethodGet, "/ocpi?date_from=2026-11-02T00:00:00Z&date_to=2026-11-04T00:00:00Z", nil)
	filtered, msg := Window(req, rows, 72*time.Hour)
	if msg != "" || len(filtered) != 2 {
		t.Fatalf("Window filtered=%+v msg=%q", filtered, msg)
	}

	badReq := httptest.NewRequest(http.MethodGet, "/ocpi?date_from=invalid", nil)
	if _, msg := Window(badReq, rows, 0); msg == "" {
		t.Fatalf("expected error for invalid date_from")
	}

	badTo := httptest.NewRequest(http.MethodGet, "/ocpi?date_to=invalid", nil)
	if _, msg := Window(badTo, rows, 0); msg == "" {
		t.Fatalf("expected error for invalid date_to")
	}

	tooWide := httptest.NewRequest(http.MethodGet, "/ocpi?date_from=2026-11-01T00:00:00Z&date_to=2026-11-10T00:00:00Z", nil)
	if _, msg := Window(tooWide, rows, 24*time.Hour); msg == "" {
		t.Fatalf("expected range error")
	}

	pageReq := httptest.NewRequest(http.MethodGet, "/ocpi?offset=1&limit=1", nil)
	chunk, hdrs, err := Paginate(pageReq, rows, 50)
	if err != nil || len(chunk) != 1 || hdrs["X-Total-Count"] != "4" || hdrs["X-Limit"] != "1" || !strings.Contains(hdrs["Link"], "offset=2") {
		t.Fatalf("unexpected Paginate result: chunk=%v hdrs=%v err=%v", chunk, hdrs, err)
	}

	if _, _, err := Paginate(httptest.NewRequest(http.MethodGet, "/ocpi?offset=abc", nil), rows, 10); err == nil {
		t.Fatalf("expected error for non-int offset")
	}
	if _, _, err := Paginate(httptest.NewRequest(http.MethodGet, "/ocpi?limit=abc", nil), rows, 10); err == nil {
		t.Fatalf("expected error for non-int limit")
	}
	emptyChunk, _, err := Paginate(httptest.NewRequest(http.MethodGet, "/ocpi?offset=99&limit=999", nil), rows, 2)
	if err != nil || len(emptyChunk) != 0 {
		t.Fatalf("unexpected clamped chunk: %v %v", emptyChunk, err)
	}
}
