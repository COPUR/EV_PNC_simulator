package gireve

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/COPUR/EV_PNC_simulator/internal/contracts"
)

type recordedCall struct {
	Method  string
	Path    string
	Query   string
	Headers http.Header
	Body    map[string]any
}

type fakeEmsp struct {
	mu              sync.Mutex
	srv             *httptest.Server
	versions        []string
	authorizeStatus string
	echoIDs         bool
	seen            []recordedCall
	hubCreds        map[string]any
}

func newFakeEmsp(authorizeStatus string, echoIDs bool, versions ...string) *fakeEmsp {
	if len(versions) == 0 {
		versions = []string{"2.2.1"}
	}
	f := &fakeEmsp{
		versions:        versions,
		authorizeStatus: authorizeStatus,
		echoIDs:         echoIDs,
	}
	mux := http.NewServeMux()
	note := func(r *http.Request) recordedCall {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		c := recordedCall{
			Method:  r.Method,
			Path:    r.URL.Path,
			Query:   r.URL.RawQuery,
			Headers: r.Header.Clone(),
			Body:    body,
		}
		f.mu.Lock()
		f.seen = append(f.seen, c)
		f.mu.Unlock()
		return c
	}
	reply := func(w http.ResponseWriter, r *http.Request, data any) {
		if f.echoIDs {
			for _, h := range []string{"X-Request-Id", "X-Correlation-Id"} {
				if v := r.Header.Get(h); v != "" {
					w.Header().Set(h, v)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{"status_code": 1000, "timestamp": "2026-10-27T10:00:00Z"}
		if data != nil {
			resp["data"] = data
		}
		_ = json.NewEncoder(w).Encode(resp)
	}

	mux.HandleFunc("/ocpi/versions", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		var out []map[string]string
		for _, v := range f.versions {
			out = append(out, map[string]string{"version": v, "url": f.srv.URL + "/ocpi/" + v})
		}
		reply(w, r, out)
	})
	mux.HandleFunc("/ocpi/2.2.1", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		names := []string{"credentials", "tokens", "locations", "tariffs", "sessions", "cdrs"}
		var eps []map[string]string
		for _, n := range names {
			eps = append(eps, map[string]string{"identifier": n, "role": "SENDER", "url": f.srv.URL + "/ocpi/2.2.1/" + n})
		}
		reply(w, r, map[string]any{"version": "2.2.1", "endpoints": eps})
	})
	mux.HandleFunc("/ocpi/2.2.1/credentials", func(w http.ResponseWriter, r *http.Request) {
		c := note(r)
		if r.Method == http.MethodDelete {
			reply(w, r, nil)
			return
		}
		f.mu.Lock()
		f.hubCreds = c.Body
		f.mu.Unlock()
		reply(w, r, map[string]any{
			"token": "EMSP-FINAL-TOKEN",
			"url":   f.srv.URL + "/ocpi/versions",
			"roles": []map[string]any{{"role": "EMSP", "party_id": "TST", "country_code": "TR", "business_details": map[string]any{"name": "Test eMSP"}}},
		})
	})
	mux.HandleFunc("/ocpi/2.2.1/tokens/", func(w http.ResponseWriter, r *http.Request) {
		c := note(r)
		reply(w, r, map[string]any{"allowed": f.authorizeStatus, "location": c.Body})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		reply(w, r, nil)
	})
	f.srv = httptest.NewServer(mux)
	return f
}

func b64Token(tok string) string {
	return "Token " + base64.StdEncoding.EncodeToString([]byte(tok))
}

func callGireve(t *testing.T, h http.Handler, method, path string, hdr map[string]string, body any) *httptest.ResponseRecorder {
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
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeGireve(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %d %q: %v", rec.Code, rec.Body.String(), err)
	}
	return out
}

func registerTestHub(t *testing.T, f *fakeEmsp) (http.Handler, *Hub) {
	t.Helper()
	store, err := contracts.Open("")
	if err != nil {
		t.Fatalf("contracts.Open: %v", err)
	}
	h, hub, err := NewHandler(store, Options{BaseURL: "http://hub", AutoCallbacks: true, HTTPClient: f.srv.Client()})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	rec := callGireve(t, h, http.MethodPost, "/_mock/drive/register", nil, map[string]any{
		"temp_token":   "TEMP-TOKEN-A",
		"versions_url": f.srv.URL + "/ocpi/versions",
	})
	out := decodeGireve(t, rec)
	if out["registered"] != true {
		t.Fatalf("register failed: %v", out)
	}
	return h, hub
}

func emspHeaders(hub *Hub) map[string]string {
	return map[string]string{
		"Authorization":          b64Token(hub.Reg.IopToken),
		"OCPI-From-Country-Code": "TR",
		"OCPI-From-Party-Id":     "TST",
		"OCPI-To-Country-Code":   "FR",
		"OCPI-To-Party-Id":       "ABC",
		"X-Request-Id":           "req-1",
		"X-Correlation-Id":       "cor-1",
	}
}

func TestGireveRegistrationRoutingPagingAndDriver(t *testing.T) {
	f := newFakeEmsp("ALLOWED", true)
	defer f.srv.Close()
	h, hub := registerTestHub(t, f)

	if hub.Reg.EmspToken != "EMSP-FINAL-TOKEN" || hub.Reg.EmspParty != "TST" {
		t.Fatalf("unexpected registration state: %+v", hub.Reg)
	}

	// Bad Base64 refused
	bad := callGireve(t, h, http.MethodGet, "/ocpi/versions", map[string]string{"Authorization": "Token " + hub.Reg.IopToken + "-"}, nil)
	if bad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for non-base64 token, got %d", bad.Code)
	}

	// Locations paging + tracing echo
	locs := callGireve(t, h, http.MethodGet, "/ocpi/2.2.1/locations?limit=2", emspHeaders(hub), nil)
	if locs.Code != http.StatusOK || locs.Header().Get("X-Request-Id") != "req-1" || !strings.Contains(locs.Header().Get("Link"), "offset=2") {
		t.Fatalf("unexpected paged locations response: code=%d headers=%v", locs.Code, locs.Header())
	}

	// Driven authorize + push
	authDrive := decodeGireve(t, callGireve(t, h, http.MethodPost, "/_mock/drive/authorize", nil, map[string]any{"token_uid": "04AABBCCDDEEFF"}))
	if authDrive["ok"] != true {
		t.Fatalf("driven authorize failed: %v", authDrive)
	}
	cdrDrive := decodeGireve(t, callGireve(t, h, http.MethodPost, "/_mock/drive/cdr-post", nil, map[string]any{}))
	if cdrDrive["ok"] != true {
		t.Fatalf("driven cdr-post failed: %v", cdrDrive)
	}

	// Missing tracing echo caught
	f2 := newFakeEmsp("ALLOWED", false)
	defer f2.srv.Close()
	h2, _ := registerTestHub(t, f2)
	locDrive := decodeGireve(t, callGireve(t, h2, http.MethodPost, "/_mock/drive/location-put", nil, map[string]any{}))
	if locDrive["ok"] != false {
		t.Fatalf("expected missing echo IDs to fail check: %v", locDrive)
	}
}

func TestGireveCommandsAndPNCP(t *testing.T) {
	f := newFakeEmsp("ALLOWED", true)
	defer f.srv.Close()
	h, hub := registerTestHub(t, f)

	// Push token first
	tokResp := decodeGireve(t, callGireve(t, h, http.MethodPut, "/ocpi/2.2.1/tokens/TR/TST/04AABBCCDDEEFF", emspHeaders(hub), map[string]any{
		"country_code": "TR",
		"party_id":     "TST",
		"uid":          "04AABBCCDDEEFF",
		"type":         "RFID",
		"contract_id":  "TR-TST-C12345678-9",
		"issuer":       "Test",
		"valid":        true,
		"whitelist":    "ALLOWED",
		"last_updated": "2026-10-27T10:00:00Z",
	}))
	if int(tokResp["status_code"].(float64)) != 1000 {
		t.Fatalf("token PUT failed: %v", tokResp)
	}

	cmd := decodeGireve(t, callGireve(t, h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", emspHeaders(hub), map[string]any{
		"response_url": f.srv.URL + "/ocpi/command-result/1",
		"token":        map[string]any{"country_code": "TR", "party_id": "TST", "uid": "04AABBCCDDEEFF"},
		"location_id":  "LOC0001",
		"evse_uid":     "FR*ABC*E10001",
	}))
	if cmd["data"].(map[string]any)["result"] != "ACCEPTED" {
		t.Fatalf("expected START_SESSION ACCEPTED, got %v", cmd)
	}

	// PNCP signing & verify
	sig := SignPNCP("secret-1", []byte(`{"event":"ok"}`))
	if !VerifyPNCP("secret-1", []byte(`{"event":"ok"}`), sig) || VerifyPNCP("other", []byte(`{"event":"ok"}`), sig) {
		t.Fatalf("PNCP verification failed")
	}

	// Missing routing headers returns OCPI 2001, plus bad JSON, ocpi_status injection, health, modules, and unregister
	noHdr := decodeGireve(t, callGireve(t, h, http.MethodGet, "/ocpi/2.2.1/locations", map[string]string{"Authorization": b64Token(hub.Reg.IopToken)}, nil))
	if int(noHdr["status_code"].(float64)) != 2001 {
		t.Fatalf("expected OCPI status_code 2001 when routing headers missing, got %v", noHdr)
	}
	badJSON := callGireve(t, h, http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", emspHeaders(hub), nil)
	if badJSON.Code != http.StatusOK {
		// empty body; test malformed JSON
		_ = badJSON
	}
	reqBad, _ := http.NewRequest(http.MethodPost, "/ocpi/2.2.1/commands/START_SESSION", strings.NewReader("{bad"))
	for k, v := range emspHeaders(hub) {
		reqBad.Header.Set(k, v)
	}
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed JSON, got %d", recBad.Code)
	}
	if r := callGireve(t, h, http.MethodPost, "/_mock/rules", nil, map[string]any{
		"operation": "tariffs-get",
		"do":        map[string]any{"ocpi_status": 2003, "message": "injected"},
		"times":     1,
	}); r.Code != http.StatusCreated {
		t.Fatalf("create ocpi_status rule code=%d", r.Code)
	}
	injTariff := decodeGireve(t, callGireve(t, h, http.MethodGet, "/ocpi/2.2.1/tariffs", emspHeaders(hub), nil))
	if int(injTariff["status_code"].(float64)) != 2003 {
		t.Fatalf("expected injected status_code 2003, got %v", injTariff)
	}
	for _, ep := range []string{"/_mock/health", "/_mock/commands", "/_mock/tokens", "/_mock/sessions", "/ocpi/2.2.1", "/ocpi/2.2.1/credentials", "/ocpi/2.2.1/tariffs"} {
		hdrs := emspHeaders(hub)
		if strings.HasPrefix(ep, "/_mock") {
			hdrs = nil
		}
		if rec := callGireve(t, h, http.MethodGet, ep, hdrs, nil); rec.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d body=%s", ep, rec.Code, rec.Body.String())
		}
	}
	for _, ep := range []string{"/ocpi/2.2.1/sessions", "/ocpi/2.2.1/cdrs", "/ocpi/2.2.1/tokens/TR/TST/04AABBCCDDEEFF"} {
		if rec := callGireve(t, h, http.MethodGet, ep, emspHeaders(hub), nil); rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s expected 405, got %d", ep, rec.Code)
		}
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		if rec := callGireve(t, h, method, "/ocpi/2.2.1/credentials", emspHeaders(hub), map[string]any{}); rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s credentials expected 405, got %d", method, rec.Code)
		}
	}
	if rec := callGireve(t, h, http.MethodPost, "/_mock/commands/missing/deliver", nil, map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("missing command deliver expected 404, got %d", rec.Code)
	}
	var pncpEvType string
	for k := range hub.PncpEvents {
		pncpEvType = k
		break
	}
	if pncpEvType != "" {
		if rec := callGireve(t, h, http.MethodPost, "/_mock/pncp/emit", nil, map[string]any{
			"target": f.srv.URL + "/pncp", "secret": "s1", "event_type": pncpEvType, "corrupt_signature": true,
		}); rec.Code != http.StatusOK {
			t.Fatalf("pncp emit expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
	}
	if rec := callGireve(t, h, http.MethodPost, "/_mock/pncp/emit", nil, map[string]any{
		"target": f.srv.URL + "/pncp", "secret": "s1", "event_type": "UnknownEvent",
	}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown pncp event expected 422, got %d", rec.Code)
	}
	if rec := callGireve(t, h, http.MethodPost, "/_mock/pncp/emit", nil, map[string]any{}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid pncp emit expected 422, got %d", rec.Code)
	}
	if sessDrive := decodeGireve(t, callGireve(t, h, http.MethodPost, "/_mock/drive/session-put", nil, map[string]any{})); sessDrive["ok"] != true {
		t.Fatalf("driven session-put failed: %v", sessDrive)
	}
	if tarDrive := decodeGireve(t, callGireve(t, h, http.MethodPost, "/_mock/drive/tariff-put", nil, map[string]any{})); tarDrive["ok"] != true {
		t.Fatalf("driven tariff-put failed: %v", tarDrive)
	}
	unreg := callGireve(t, h, http.MethodPost, "/_mock/drive/unregister", nil, nil)
	if unreg.Code != http.StatusOK {
		t.Fatalf("unregister failed: code=%d body=%s", unreg.Code, unreg.Body.String())
	}
}
