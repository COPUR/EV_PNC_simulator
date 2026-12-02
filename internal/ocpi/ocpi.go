// Package ocpi provides OCPI 2.2.1 envelope, Base64 Token header, routing/tracing headers, and pagination helpers.
package ocpi

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	OK                 = 1000
	GenericClientError = 2000
	InvalidParameters  = 2001
	UnknownLocation    = 2003
	UnknownToken       = 2004
	GenericServerError = 3000
)

// RoutingAndTracingHeaders lists all headers required on GIREVE OCPI module requests.
var RoutingAndTracingHeaders = []string{
	"ocpi-to-country-code", "ocpi-to-party-id",
	"ocpi-from-country-code", "ocpi-from-party-id",
	"x-request-id", "x-correlation-id",
}

// NowISO returns current UTC RFC3339 seconds string.
func NowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05Z")
}

// Envelope constructs a standard OCPI response map.
func Envelope(data any, statusCode int, message string) map[string]any {
	out := map[string]any{
		"status_code": statusCode,
		"timestamp":   NowISO(),
	}
	if data != nil {
		out["data"] = data
	}
	if message != "" {
		out["status_message"] = message
	}
	return out
}

// EchoTracingHeaders copies x-request-id and x-correlation-id from request to response headers.
func EchoTracingHeaders(r *http.Request, base map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	if r != nil {
		for _, k := range []string{"X-Request-ID", "X-Correlation-ID"} {
			if val := r.Header.Get(k); val != "" {
				out[k] = val
			}
		}
	}
	return out
}

// EncodeToken encodes raw OCPI token as `Token <base64>`.
func EncodeToken(raw string) string {
	return "Token " + base64.StdEncoding.EncodeToString([]byte(raw))
}

// DecodeToken extracts and Base64-decodes a `Token <base64>` header value.
func DecodeToken(hdr string) (string, bool) {
	if !strings.HasPrefix(hdr, "Token ") {
		return "", false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(hdr[6:]))
	if err != nil {
		return "", false
	}
	return string(raw), true
}

// MissingHeaders returns lowercase header names missing from the HTTP request.
func MissingHeaders(r *http.Request, required []string) []string {
	var missing []string
	for _, h := range required {
		if r.Header.Get(h) == "" {
			missing = append(missing, h)
		}
	}
	return missing
}

// Window filters rows by ISO-8601 date_from and date_to against last_updated.
func Window(r *http.Request, rows []map[string]any, maxRange time.Duration) ([]map[string]any, string) {
	dfrom := r.URL.Query().Get("date_from")
	dto := r.URL.Query().Get("date_to")
	var start, end *time.Time
	if dfrom != "" {
		t, err := parseISO(dfrom)
		if err != nil {
			return nil, "date_from and date_to must be ISO 8601 timestamps"
		}
		start = &t
	}
	if dto != "" {
		t, err := parseISO(dto)
		if err != nil {
			return nil, "date_from and date_to must be ISO 8601 timestamps"
		}
		end = &t
	}
	if maxRange > 0 && start != nil {
		effectiveEnd := time.Now().UTC()
		if end != nil {
			effectiveEnd = *end
		}
		if effectiveEnd.Sub(*start) > maxRange {
			return nil, "the requested date range is longer than this server allows"
		}
	}
	var keep []map[string]any
	for _, row := range rows {
		luStr, _ := row["last_updated"].(string)
		lu, err := parseISO(luStr)
		if err != nil {
			continue
		}
		if start != nil && lu.Before(*start) {
			continue
		}
		if end != nil && !lu.Before(*end) {
			continue
		}
		keep = append(keep, row)
	}
	return keep, ""
}

// Paginate applies OCPI offset/limit slicing and sets X-Total-Count, X-Limit, and optional Link header.
func Paginate(r *http.Request, rows []map[string]any, maxLimit int) ([]map[string]any, map[string]string, error) {
	offset := 0
	limit := maxLimit
	if rawOff := r.URL.Query().Get("offset"); rawOff != "" {
		v, err := strconv.Atoi(rawOff)
		if err != nil {
			return nil, nil, fmt.Errorf("offset must be integer")
		}
		if v > 0 {
			offset = v
		}
	}
	if rawLim := r.URL.Query().Get("limit"); rawLim != "" {
		v, err := strconv.Atoi(rawLim)
		if err != nil {
			return nil, nil, fmt.Errorf("limit must be integer")
		}
		if v < 1 {
			v = 1
		}
		if v > maxLimit {
			v = maxLimit
		}
		limit = v
	}
	end := offset + limit
	if offset > len(rows) {
		offset = len(rows)
	}
	if end > len(rows) {
		end = len(rows)
	}
	chunk := rows[offset:end]
	if chunk == nil {
		chunk = []map[string]any{}
	}
	hdrs := map[string]string{
		"X-Total-Count": strconv.Itoa(len(rows)),
		"X-Limit":       strconv.Itoa(limit),
	}
	if end < len(rows) {
		q := r.URL.Query()
		q.Set("offset", strconv.Itoa(end))
		q.Set("limit", strconv.Itoa(limit))
		u := url.URL{Scheme: "http", Host: r.Host, Path: r.URL.Path, RawQuery: q.Encode()}
		if u.Host == "" {
			u.Host = "localhost"
		}
		hdrs["Link"] = fmt.Sprintf("<%s>; rel=\"next\"", u.String())
	}
	return chunk, hdrs, nil
}

func parseISO(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q", s)
}
