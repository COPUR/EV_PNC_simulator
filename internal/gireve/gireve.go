// Package gireve implements the GIREVE IOP (OCPI 2.2.1 + PNCP webhooks) contract-driven mock HTTP server.
package gireve

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/COPUR/EV_PNC_simulator/internal/contracts"
	"github.com/COPUR/EV_PNC_simulator/internal/inject"
	"github.com/COPUR/EV_PNC_simulator/internal/mockcore"
	"github.com/COPUR/EV_PNC_simulator/internal/ocpi"
)

const (
	ProfileFile     = "gireve-ocpi-2.2.1.profile.yaml"
	PncpEventsFile  = "gireve-pncp-events.asyncapi.yaml"
	Version         = "2.2.1"
	HubCountry      = "FR"
	HubParty        = "107"
	CpoCountry      = "FR"
	CpoParty        = "ABC"
	DefaultEmspCC   = "TR"
	DefaultEmspPty  = "TST"
	DefaultUID      = "04AABBCCDDEEFF"
	SignatureHeader = "payload-signature"
)

var (
	reHexUID            = regexp.MustCompile(`^[0-9A-F]+$`)
	reEMAID             = regexp.MustCompile(`^[A-Z]{2}[*-]?[A-Z0-9]{3}[*-]?C[A-Z0-9]{8}[*-]?[0-9A-Z]$`)
	allCmds             = map[string]bool{"START_SESSION": true, "STOP_SESSION": true, "RESERVE_NOW": true, "CANCEL_RESERVATION": true, "UNLOCK_CONNECTOR": true}
	validCommandResults = map[string]bool{
		"ACCEPTED": true, "REJECTED": true, "FAILED": true, "TIMEOUT": true,
		"CANCELED_RESERVATION": true, "UNKNOWN_RESERVATION": true,
		"EVSE_OCCUPIED": true, "EVSE_INOPERATIVE": true, "NOT_SUPPORTED": true,
	}
	tokenReq = []string{"country_code", "party_id", "uid", "type", "contract_id", "issuer", "valid", "whitelist", "last_updated"}
	driven   = []string{"register", "unregister", "authorize", "location-put", "tariff-put", "session-put", "session-patch", "cdr-post"}
	allowed  = map[string]bool{"ALLOWED": true, "BLOCKED": true, "EXPIRED": true, "NO_CREDIT": true, "NOT_ALLOWED": true}
)

// Registration holds live eMSP credentials registered via Register-FromIOP.
type Registration struct {
	Registered    bool
	IopToken      string
	EmspToken     string
	EmspEndpoints map[string]string
	EmspCC        string
	EmspParty     string
}

// Options configures base URL and callback mode.
type Options struct {
	BaseURL       string
	AutoCallbacks bool
	HTTPClient    *http.Client
}

// Hub encapsulates GIREVE IOP state.
type Hub struct {
	mu            sync.Mutex
	Store         *contracts.Store
	Mock          *mockcore.Mock
	Profile       map[string]any
	BaseURL       string
	AutoCallbacks bool
	Client        *http.Client
	Reg           Registration
	Tokens        map[string]map[string]any
	Commands      map[string]map[string]any
	Sessions      map[string]map[string]any
	Locations     []map[string]any
	Tariffs       []map[string]any
	PncpEvents    map[string]bool
}

// NewHandler creates the GIREVE OCPI 2.2.1 + PNCP http.Handler from pinned profiles.
func NewHandler(store *contracts.Store, opts Options) (http.Handler, *Hub, error) {
	if opts.BaseURL == "" {
		opts.BaseURL = "http://testserver"
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	prof, err := store.Profile(ProfileFile)
	if err != nil {
		return nil, nil, err
	}
	pncpEvts := map[string]bool{}
	if pdoc, perr := store.Profile(PncpEventsFile); perr == nil {
		if comps, ok := pdoc["components"].(map[string]any); ok {
			if msgs, ok := comps["messages"].(map[string]any); ok {
				for _, mv := range msgs {
					mm, _ := mv.(map[string]any)
					if pl, ok := mm["payload"].(map[string]any); ok {
						if props, ok := pl["properties"].(map[string]any); ok {
							if et, ok := props["eventtype"].(map[string]any); ok {
								for _, v := range toStrSlice(et["enum"]) {
									pncpEvts[v] = true
								}
							}
						}
					}
				}
			}
		}
	}

	h := &Hub{
		Store:         store,
		Mock:          mockcore.New("gireve"),
		Profile:       prof,
		BaseURL:       strings.TrimRight(opts.BaseURL, "/"),
		AutoCallbacks: opts.AutoCallbacks,
		Client:        opts.HTTPClient,
		PncpEvents:    pncpEvts,
	}
	h.Reset()

	mux := http.NewServeMux()
	servedKeys := []string{
		"versions", "version-details", "credentials-get", "credentials-write",
		"locations-get", "tariffs-get", "sessions-get", "cdrs-get",
		"token-put", "token-other", "command",
	}
	knownOps := func() map[string]bool {
		m := map[string]bool{"pncp-webhook": true}
		for _, k := range servedKeys {
			m[k] = true
		}
		for _, k := range driven {
			m[k] = true
		}
		return m
	}
	describe := func() map[string]any {
		pSum, _ := store.ProfileSHA256(ProfileFile)
		sortedServed := append([]string(nil), servedKeys...)
		sort.Strings(sortedServed)
		sortedPncp := make([]string, 0, len(h.PncpEvents))
		for k := range h.PncpEvents {
			sortedPncp = append(sortedPncp, k)
		}
		sort.Strings(sortedPncp)
		h.mu.Lock()
		reg := h.Reg.Registered
		h.mu.Unlock()
		return map[string]any{
			"profile":        map[string]string{ProfileFile: pSum},
			"ocpi_version":   Version,
			"served":         sortedServed,
			"driven":         driven,
			"registered":     reg,
			"auto_callbacks": h.AutoCallbacks,
			"pncp_events":    sortedPncp,
		}
	}
	mockcore.MountAdmin(mux, h.Mock, knownOps, describe, h.Reset)

	// Extra admin / driver endpoints
	mux.HandleFunc("POST /_mock/drive/{key}", h.handleDrive)
	mux.HandleFunc("GET /_mock/commands", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		rows := make([]map[string]any, 0, len(h.Commands))
		for _, v := range h.Commands {
			rows = append(rows, v)
		}
		h.mu.Unlock()
		mockcore.WriteJSON(w, http.StatusOK, nil, rows)
	})
	mux.HandleFunc("POST /_mock/commands/{uid}/deliver", func(w http.ResponseWriter, r *http.Request) {
		uid := r.PathValue("uid")
		h.mu.Lock()
		_, ok := h.Commands[uid]
		h.mu.Unlock()
		if !ok {
			mockcore.WriteJSON(w, http.StatusNotFound, nil, map[string]any{"error": "no such command"})
			return
		}
		var spec map[string]any
		_ = json.NewDecoder(r.Body).Decode(&spec)
		resStr, _ := spec["result"].(string)
		if resStr != "" && !validCommandResults[resStr] {
			mockcore.WriteJSON(w, http.StatusUnprocessableEntity, nil, map[string]any{"error": fmt.Sprintf("invalid command result %q", resStr)})
			return
		}
		out := h.DeliverResult(uid, resStr)
		mockcore.WriteJSON(w, http.StatusOK, nil, out)
	})
	mux.HandleFunc("GET /_mock/tokens", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		rows := make([]map[string]any, 0, len(h.Tokens))
		for _, v := range h.Tokens {
			rows = append(rows, v)
		}
		h.mu.Unlock()
		mockcore.WriteJSON(w, http.StatusOK, nil, rows)
	})
	mux.HandleFunc("GET /_mock/sessions", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		rows := make([]map[string]any, 0, len(h.Sessions))
		for _, v := range h.Sessions {
			rows = append(rows, v)
		}
		h.mu.Unlock()
		mockcore.WriteJSON(w, http.StatusOK, nil, rows)
	})
	mux.HandleFunc("POST /_mock/pncp/emit", func(w http.ResponseWriter, r *http.Request) {
		var spec map[string]any
		_ = json.NewDecoder(r.Body).Decode(&spec)
		target, _ := spec["target"].(string)
		secret, _ := spec["secret"].(string)
		evType, _ := spec["event_type"].(string)
		if target == "" || secret == "" || evType == "" {
			mockcore.WriteJSON(w, http.StatusUnprocessableEntity, nil, map[string]any{"error": "target, secret, and event_type required"})
			return
		}
		if !h.PncpEvents[evType] {
			mockcore.WriteJSON(w, http.StatusUnprocessableEntity, nil, map[string]any{"error": "unknown event_type"})
			return
		}
		loggedSpec := map[string]any{"target": target, "event_type": evType}
		rule := h.Mock.Rules.Take(map[string]bool{"pncp-webhook": true}, loggedSpec, nil)
		idx := h.Mock.Record(r, "pncp-webhook", nil, loggedSpec, rule)
		if ok, st, hdrs, early := mockcore.PreResponse(rule); ok {
			rb := mockcore.WriteJSON(w, st, hdrs, early)
			h.Mock.Finish(idx, st, rb)
			return
		}
		corrupt, _ := spec["corrupt_signature"].(bool)
		dataMap, _ := spec["data"].(map[string]any)
		if dataMap == nil {
			dataMap = map[string]any{}
		}
		env := map[string]any{"timestamp": ocpi.NowISO(), "eventtype": evType, "data": dataMap}
		raw, _ := json.Marshal(env)
		sig := SignPNCP(secret, raw)
		if corrupt {
			if sig[0] == 'A' {
				sig = "B" + sig[1:]
			} else {
				sig = "A" + sig[1:]
			}
		}
		req, _ := http.NewRequest(http.MethodPost, target, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(SignatureHeader, sig)
		resp, err := h.Client.Do(req)
		if err != nil {
			rb := mockcore.WriteJSON(w, http.StatusBadGateway, nil, map[string]any{"error": err.Error()})
			h.Mock.Finish(idx, http.StatusBadGateway, rb)
			return
		}
		rb, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		resp.Body.Close()
		out := mockcore.WriteJSON(w, http.StatusOK, nil, map[string]any{
			"sent":             env,
			"signature_header": SignatureHeader,
			"status":           resp.StatusCode,
			"response_body":    string(rb),
		})
		h.Mock.Finish(idx, http.StatusOK, out)
	})

	// Served OCPI endpoints
	v := "/ocpi/" + Version
	mux.HandleFunc("GET /ocpi/versions", h.wrap("versions", false, func(r *http.Request, _ any, _ map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
		return 200, nil, ocpi.Envelope([]map[string]string{{"version": Version, "url": h.BaseURL + v}}, ocpi.OK, ""), ""
	}))
	mux.HandleFunc("GET "+v, h.wrap("version-details", false, func(r *http.Request, _ any, _ map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
		return 200, nil, ocpi.Envelope(map[string]any{"version": Version, "endpoints": h.advertisedModules()}, ocpi.OK, ""), ""
	}))
	credFn := h.wrap("credentials-get", false, func(r *http.Request, _ any, _ map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
		if r.Method != http.MethodGet {
			return 405, nil, ocpi.Envelope(nil, ocpi.GenericClientError, "credentials update is not implemented: unregister, then register again"), ""
		}
		h.mu.Lock()
		tok := h.Reg.IopToken
		h.mu.Unlock()
		return 200, nil, ocpi.Envelope(map[string]any{
			"token": tok, "url": h.BaseURL + "/ocpi/versions", "roles": []map[string]any{hubRole()},
		}, ocpi.OK, ""), ""
	})
	mux.HandleFunc("GET "+v+"/credentials", credFn)
	mux.HandleFunc("POST "+v+"/credentials", h.wrap("credentials-write", false, func(_ *http.Request, _ any, _ map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
		return 405, nil, ocpi.Envelope(nil, ocpi.GenericClientError, "credentials update is not implemented: unregister, then register again"), ""
	}))
	mux.HandleFunc("PUT "+v+"/credentials", h.wrap("credentials-write", false, func(_ *http.Request, _ any, _ map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
		return 405, nil, ocpi.Envelope(nil, ocpi.GenericClientError, "credentials update is not implemented: unregister, then register again"), ""
	}))
	mux.HandleFunc("DELETE "+v+"/credentials", h.wrap("credentials-write", false, func(_ *http.Request, _ any, _ map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
		return 405, nil, ocpi.Envelope(nil, ocpi.GenericClientError, "credentials update is not implemented: unregister, then register again"), ""
	}))

	mux.HandleFunc("GET "+v+"/locations", h.wrap("locations-get", true, func(r *http.Request, _ any, _ map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
		return h.pullRows(r, h.Locations, 0)
	}))
	mux.HandleFunc("GET "+v+"/tariffs", h.wrap("tariffs-get", true, func(r *http.Request, _ any, _ map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
		return h.pullRows(r, h.Tariffs, 31*24*time.Hour)
	}))
	notImpl := h.wrap("sessions-get", true, func(_ *http.Request, _ any, _ map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
		return 405, nil, ocpi.Envelope(nil, ocpi.GenericClientError, "not implemented by the IOP (see the GIREVE profile)"), ""
	})
	mux.HandleFunc("GET "+v+"/sessions", notImpl)
	mux.HandleFunc("GET "+v+"/cdrs", h.wrap("cdrs-get", true, func(_ *http.Request, _ any, _ map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
		return 405, nil, ocpi.Envelope(nil, ocpi.GenericClientError, "not implemented by the IOP (see the GIREVE profile)"), ""
	}))
	mux.HandleFunc("PUT "+v+"/tokens/{country_code}/{party_id}/{token_uid}", h.wrap("token-put", true, h.handleTokenPut))
	tokOther := h.wrap("token-other", true, func(_ *http.Request, _ any, _ map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
		return 405, nil, ocpi.Envelope(nil, ocpi.GenericClientError, "not implemented by the IOP (see the GIREVE profile)"), ""
	})
	mux.HandleFunc("GET "+v+"/tokens/{country_code}/{party_id}/{token_uid}", tokOther)
	mux.HandleFunc("PATCH "+v+"/tokens/{country_code}/{party_id}/{token_uid}", tokOther)
	mux.HandleFunc("POST "+v+"/commands/{command}", h.wrap("command", true, h.handleCommand))

	return mux, h, nil
}

// Reset restores initial locations, tariffs, and empties registration/tokens/commands/sessions.
func (h *Hub) Reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.Reg = Registration{EmspCC: DefaultEmspCC, EmspParty: DefaultEmspPty, EmspEndpoints: map[string]string{}}
	h.Tokens = map[string]map[string]any{}
	h.Commands = map[string]map[string]any{}
	h.Sessions = map[string]map[string]any{}
	h.Locations = defaultLocations()
	h.Tariffs = defaultTariffs()
}

// SignPNCP computes Base64-encoded HMAC-SHA256 of the raw body.
func SignPNCP(secret string, raw []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyPNCP checks a `payload-signature` header in constant time.
func VerifyPNCP(secret string, raw []byte, header string) bool {
	return hmac.Equal([]byte(SignPNCP(secret, raw)), []byte(header))
}

// VerifyPNCPRequest validates the `payload-signature` HMAC-SHA256 header on an incoming PNCP webhook.
func VerifyPNCPRequest(secret string, raw []byte, headers http.Header) error {
	if secret == "" {
		return fmt.Errorf("pncp hmac secret is required")
	}
	sig := strings.TrimSpace(headers.Get(SignatureHeader))
	if sig == "" {
		return fmt.Errorf("missing %s header", SignatureHeader)
	}
	if !VerifyPNCP(secret, raw, sig) {
		return fmt.Errorf("invalid %s HMAC-SHA256 signature", SignatureHeader)
	}
	return nil
}

func (h *Hub) wrap(
	key string,
	module bool,
	fn func(*http.Request, any, map[string]string, *inject.Rule) (int, map[string]string, any, string),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body any
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				idx := h.Mock.Record(r, key, nil, string(raw), nil)
				rb := mockcore.WriteJSON(w, http.StatusBadRequest, ocpi.EchoTracingHeaders(r, nil), ocpi.Envelope(nil, ocpi.GenericClientError, "body is not JSON"))
				h.Mock.Finish(idx, http.StatusBadRequest, rb)
				return
			}
		}
		params := map[string]string{
			"country_code": r.PathValue("country_code"),
			"party_id":     r.PathValue("party_id"),
			"token_uid":    r.PathValue("token_uid"),
			"command":      r.PathValue("command"),
		}
		rule := h.Mock.Rules.Take(map[string]bool{key: true}, body, params)
		idx := h.Mock.Record(r, key, params, body, rule)
		if ok, st, hdrs, early := mockcore.PreResponse(rule); ok {
			rb := mockcore.WriteJSON(w, st, hdrs, early)
			h.Mock.Finish(idx, st, rb)
			return
		}
		if rule != nil && rule.Do["ocpi_status"] != nil {
			sc := intVal(rule.Do["ocpi_status"], ocpi.GenericClientError)
			msg := strOr(rule.Do["message"], "injected")
			rb := mockcore.WriteJSON(w, http.StatusOK, ocpi.EchoTracingHeaders(r, nil), ocpi.Envelope(nil, sc, msg))
			st := http.StatusOK
			h.Mock.Finish(idx, st, rb)
			return
		}
		if !h.authenticate(r) {
			hdr := r.Header.Get("Authorization")
			why := "unknown or missing token"
			if hdr != "" {
				if _, ok := ocpi.DecodeToken(hdr); !ok {
					why = "token is not Base64 encoded"
				}
			}
			rb := mockcore.WriteJSON(w, http.StatusUnauthorized, ocpi.EchoTracingHeaders(r, nil), ocpi.Envelope(nil, ocpi.GenericClientError, why))
			h.Mock.Finish(idx, http.StatusUnauthorized, rb)
			return
		}
		if module {
			if missing := ocpi.MissingHeaders(r, ocpi.RoutingAndTracingHeaders); len(missing) > 0 {
				rb := mockcore.WriteJSON(w, http.StatusOK, ocpi.EchoTracingHeaders(r, nil), ocpi.Envelope(nil, ocpi.InvalidParameters, "missing headers: "+strings.Join(missing, ", ")))
				h.Mock.Finish(idx, http.StatusOK, rb)
				return
			}
		}
		st, hdrs, payload, cmdUID := fn(r, body, params, rule)
		rb := mockcore.WriteJSON(w, st, ocpi.EchoTracingHeaders(r, hdrs), payload)
		h.Mock.Finish(idx, st, rb)
		if cmdUID != "" && h.AutoCallbacks {
			go h.DeliverResult(cmdUID, "")
		}
	}
}

func (h *Hub) authenticate(r *http.Request) bool {
	tok, ok := ocpi.DecodeToken(r.Header.Get("Authorization"))
	if !ok {
		return false
	}
	h.mu.Lock()
	expected := h.Reg.IopToken
	h.mu.Unlock()
	return expected != "" && tok == expected
}

func (h *Hub) advertisedModules() []map[string]string {
	roles := []struct{ mod, role string }{
		{"credentials", "SENDER"}, {"locations", "SENDER"}, {"tariffs", "SENDER"},
		{"tokens", "RECEIVER"}, {"commands", "RECEIVER"},
	}
	supported := map[string]bool{}
	if mods, ok := h.Profile["modules"].(map[string]any); ok {
		for _, m := range toStrSlice(mods["supported"]) {
			supported[m] = true
		}
	}
	var out []map[string]string
	for _, item := range roles {
		if len(supported) == 0 || supported[item.mod] {
			out = append(out, map[string]string{"identifier": item.mod, "role": item.role, "url": h.BaseURL + "/ocpi/" + Version + "/" + item.mod})
		}
	}
	return out
}

func (h *Hub) pullRows(r *http.Request, rows []map[string]any, maxRange time.Duration) (int, map[string]string, any, string) {
	win, prob := ocpi.Window(r, rows, maxRange)
	if prob != "" {
		return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, prob), ""
	}
	page, hdrs, err := ocpi.Paginate(r, win, h.pageLimit())
	if err != nil {
		return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, "offset and limit must be integers"), ""
	}
	return http.StatusOK, hdrs, ocpi.Envelope(page, ocpi.OK, ""), ""
}

func (h *Hub) handleTokenPut(_ *http.Request, body any, params map[string]string, _ *inject.Rule) (int, map[string]string, any, string) {
	refuse := func(msg string) (int, map[string]string, any, string) {
		return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, msg), ""
	}
	bm, ok := body.(map[string]any)
	if !ok {
		return refuse("token object expected")
	}
	var missing []string
	for _, f := range tokenReq {
		if _, exists := bm[f]; !exists {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return refuse("missing fields: " + strings.Join(missing, ", "))
	}
	if strOr(bm["country_code"], "") != params["country_code"] ||
		strOr(bm["party_id"], "") != params["party_id"] ||
		strOr(bm["uid"], "") != params["token_uid"] {
		return refuse("country_code, party_id and uid must equal the URL")
	}
	tt := strOr(bm["type"], "")
	uid := strOr(bm["uid"], "")
	if (tt != "RFID" && tt != "AD_HOC_USER" && tt != "APP_USER" && tt != "OTHER") || (tt == "OTHER" && reEMAID.MatchString(uid)) {
		return refuse("Plug&Charge (eMAID) tokens are not pushed; they are authorized in real time")
	}
	if tt == "RFID" {
		if !reHexUID.MatchString(uid) || len(uid)%2 != 0 || (len(uid)/2 != 4 && len(uid)/2 != 7) {
			return refuse("RFID uid must be upper-case hex of 4 or 7 bytes")
		}
	}
	key := fmt.Sprintf("%s|%s|%s", params["country_code"], params["party_id"], params["token_uid"])
	h.mu.Lock()
	_, exists := h.Tokens[key]
	h.Tokens[key] = bm
	h.mu.Unlock()
	code := http.StatusOK
	if !exists {
		code = http.StatusCreated
	}
	return code, nil, ocpi.Envelope(nil, ocpi.OK, ""), ""
}

func (h *Hub) handleCommand(_ *http.Request, body any, params map[string]string, rule *inject.Rule) (int, map[string]string, any, string) {
	name := params["command"]
	if !allCmds[name] {
		return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, "unknown command "+name), ""
	}
	if name != "START_SESSION" && name != "STOP_SESSION" {
		return http.StatusOK, nil, ocpi.Envelope(map[string]any{"result": "NOT_SUPPORTED", "timeout": 30, "message": []any{}}, ocpi.OK, ""), ""
	}
	bm, ok := body.(map[string]any)
	if !ok || strOr(bm["response_url"], "") == "" {
		return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, "response_url is required"), ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if name == "START_SESSION" {
		tok, _ := bm["token"].(map[string]any)
		locID, _ := bm["location_id"].(string)
		evseUID, _ := bm["evse_uid"].(string)
		if tok == nil || locID == "" || evseUID == "" {
			return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, "missing fields"), ""
		}
		foundEvse := false
		for _, loc := range h.Locations {
			if loc["id"] == locID {
				for _, e := range loc["evses"].([]map[string]any) {
					if e["uid"] == evseUID {
						foundEvse = true
					}
				}
			}
		}
		if !foundEvse {
			return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.UnknownLocation, "unknown location or evse_uid"), ""
		}
		tk := fmt.Sprintf("%s|%s|%s", strOr(tok["country_code"], ""), strOr(tok["party_id"], ""), strOr(tok["uid"], ""))
		if h.Tokens[tk] == nil {
			return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.UnknownToken, "token was not pushed to the IOP"), ""
		}
		sid := newUUID()
		h.Sessions[sid] = map[string]any{"id": sid, "location_id": locID, "evse_uid": evseUID}
	} else {
		sid, _ := bm["session_id"].(string)
		if h.Sessions[sid] == nil {
			return http.StatusOK, nil, ocpi.Envelope(map[string]any{"result": "UNKNOWN_SESSION", "timeout": 30, "message": []any{}}, ocpi.OK, ""), ""
		}
	}
	uid := newUUID()
	outcome := "ACCEPTED"
	if rule != nil && rule.Do["command_result"] != nil {
		outcome = strOr(rule.Do["command_result"], "ACCEPTED")
	}
	h.Commands[uid] = map[string]any{"uid": uid, "command": name, "request": bm, "result": outcome, "delivered": nil}
	return http.StatusOK, nil, ocpi.Envelope(map[string]any{"result": "ACCEPTED", "timeout": 30, "message": []any{}}, ocpi.OK, ""), uid
}

// DeliverResult posts CommandResult to the eMSP response_url.
func (h *Hub) DeliverResult(uid string, override string) map[string]any {
	h.mu.Lock()
	cmd := h.Commands[uid]
	if cmd == nil {
		h.mu.Unlock()
		return map[string]any{}
	}
	reqMap, _ := cmd["request"].(map[string]any)
	respURL := strOr(reqMap["response_url"], "")
	outcome := strOr(override, strOr(cmd["result"], "ACCEPTED"))
	token := h.Reg.EmspToken
	cc, party := h.Reg.EmspCC, h.Reg.EmspParty
	h.mu.Unlock()

	raw, _ := json.Marshal(map[string]any{"result": outcome, "message": []any{}})
	req, _ := http.NewRequest(http.MethodPost, respURL, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", ocpi.EncodeToken(token))
	req.Header.Set("X-Request-ID", newUUID())
	req.Header.Set("X-Correlation-ID", newUUID())
	req.Header.Set("OCPI-from-country-code", CpoCountry)
	req.Header.Set("OCPI-from-party-id", CpoParty)
	req.Header.Set("OCPI-to-country-code", cc)
	req.Header.Set("OCPI-to-party-id", party)
	resp, err := h.Client.Do(req)
	var deliv map[string]any
	if err != nil {
		deliv = map[string]any{"result": outcome, "error": err.Error()}
	} else {
		resp.Body.Close()
		deliv = map[string]any{"result": outcome, "status": resp.StatusCode}
	}
	h.mu.Lock()
	cmd["delivered"] = deliv
	h.mu.Unlock()
	return deliv
}

func (h *Hub) handleDrive(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	var spec map[string]any
	_ = json.NewDecoder(r.Body).Decode(&spec)
	if spec == nil {
		spec = map[string]any{}
	}
	switch key {
	case "register":
		vurl, _ := spec["versions_url"].(string)
		ttok, _ := spec["temp_token"].(string)
		if vurl == "" || ttok == "" {
			mockcore.WriteJSON(w, http.StatusUnprocessableEntity, nil, map[string]any{"error": "versions_url and temp_token required"})
			return
		}
		out, err := h.driveRegister(vurl, ttok)
		if err != nil {
			mockcore.WriteJSON(w, http.StatusBadGateway, nil, map[string]any{"error": err.Error()})
			return
		}
		mockcore.WriteJSON(w, http.StatusOK, nil, out)
	case "unregister":
		out, err := h.driveUnregister()
		if err != nil {
			mockcore.WriteJSON(w, http.StatusBadGateway, nil, map[string]any{"error": err.Error()})
			return
		}
		mockcore.WriteJSON(w, http.StatusOK, nil, out)
	default:
		isDriven := false
		for _, d := range driven {
			if d == key {
				isDriven = true
				break
			}
		}
		if !isDriven {
			mockcore.WriteJSON(w, http.StatusNotFound, nil, map[string]any{"error": fmt.Sprintf("unknown operation %q", key)})
			return
		}
		h.mu.Lock()
		reg := h.Reg.Registered
		h.mu.Unlock()
		if !reg {
			mockcore.WriteJSON(w, http.StatusConflict, nil, map[string]any{"error": "register first"})
			return
		}
		out, err := h.driveCall(key, spec)
		if err != nil {
			mockcore.WriteJSON(w, http.StatusBadGateway, nil, map[string]any{"error": err.Error()})
			return
		}
		mockcore.WriteJSON(w, http.StatusOK, nil, out)
	}
}

func (h *Hub) driveRegister(versionsURL, tempToken string) (map[string]any, error) {
	doGet := func(u string) (int, map[string]any, error) {
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		req.Header.Set("Authorization", ocpi.EncodeToken(tempToken))
		req.Header.Set("X-Request-ID", newUUID())
		req.Header.Set("X-Correlation-ID", newUUID())
		resp, err := h.Client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, body, nil
	}
	st1, b1, err := doGet(versionsURL)
	if err != nil {
		return nil, err
	}
	var detailsURL string
	if arr, ok := b1["data"].([]any); ok && st1 == 200 {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok && m["version"] == Version {
				detailsURL, _ = m["url"].(string)
			}
		}
	}
	if detailsURL == "" {
		return map[string]any{"registered": false}, nil
	}
	st2, b2, err := doGet(detailsURL)
	if err != nil {
		return nil, err
	}
	eps := map[string]string{}
	if d, ok := b2["data"].(map[string]any); ok && st2 == 200 {
		if arr, ok := d["endpoints"].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok {
					eps[strOr(m["identifier"], "")] = strOr(m["url"], "")
				}
			}
		}
	}
	if eps["credentials"] == "" {
		return map[string]any{"registered": false}, nil
	}

	iopTok := randomHex(16)
	credBody, _ := json.Marshal(map[string]any{"token": iopTok, "url": h.BaseURL + "/ocpi/versions", "roles": []map[string]any{hubRole()}})
	req, _ := http.NewRequest(http.MethodPost, eps["credentials"], bytes.NewReader(credBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", ocpi.EncodeToken(tempToken))
	req.Header.Set("X-Request-ID", newUUID())
	req.Header.Set("X-Correlation-ID", newUUID())
	resp, err := h.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var b3 map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&b3)
	data, _ := b3["data"].(map[string]any)
	emspTok := strOr(data["token"], "")
	if (resp.StatusCode != 200 && resp.StatusCode != 201) || emspTok == "" {
		return map[string]any{"registered": false}, nil
	}
	cc, party := DefaultEmspCC, DefaultEmspPty
	if roles, ok := data["roles"].([]any); ok && len(roles) > 0 {
		if rm, ok := roles[0].(map[string]any); ok {
			cc = strOr(rm["country_code"], cc)
			party = strOr(rm["party_id"], party)
		}
	}
	h.mu.Lock()
	h.Reg = Registration{Registered: true, IopToken: iopTok, EmspToken: emspTok, EmspEndpoints: eps, EmspCC: cc, EmspParty: party}
	h.mu.Unlock()
	return map[string]any{"registered": true, "emsp_party": []string{cc, party}, "emsp_endpoints": eps}, nil
}

func (h *Hub) driveUnregister() (map[string]any, error) {
	h.mu.Lock()
	if !h.Reg.Registered {
		h.mu.Unlock()
		return map[string]any{"registered": false, "note": "not registered"}, nil
	}
	credURL := h.Reg.EmspEndpoints["credentials"]
	tok := h.Reg.EmspToken
	cc, party := h.Reg.EmspCC, h.Reg.EmspParty
	h.mu.Unlock()

	req, _ := http.NewRequest(http.MethodDelete, credURL, nil)
	req.Header.Set("Authorization", ocpi.EncodeToken(tok))
	req.Header.Set("X-Request-ID", newUUID())
	req.Header.Set("X-Correlation-ID", newUUID())
	req.Header.Set("OCPI-from-country-code", CpoCountry)
	req.Header.Set("OCPI-from-party-id", CpoParty)
	req.Header.Set("OCPI-to-country-code", cc)
	req.Header.Set("OCPI-to-party-id", party)
	resp, err := h.Client.Do(req)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	ok := resp.StatusCode == 200 || resp.StatusCode == 201
	if ok {
		h.mu.Lock()
		h.Reg.Registered = false
		h.Reg.IopToken = ""
		h.Reg.EmspToken = ""
		h.mu.Unlock()
	}
	return map[string]any{"registered": !ok}, nil
}

func (h *Hub) driveCall(key string, spec map[string]any) (map[string]any, error) {
	h.mu.Lock()
	eps := h.Reg.EmspEndpoints
	tok := h.Reg.EmspToken
	cc, party := h.Reg.EmspCC, h.Reg.EmspParty
	h.mu.Unlock()

	method := http.MethodPut
	var targetURL string
	body := spec["body"]
	switch key {
	case "authorize":
		uid := strOr(spec["token_uid"], DefaultUID)
		targetURL = strings.TrimRight(eps["tokens"], "/") + "/" + uid + "/authorize?type=" + strOr(spec["type"], "RFID")
		method = http.MethodPost
		if body == nil {
			body = map[string]any{"location_id": "LOC0001", "evse_uids": []string{"FR*ABC*E10001"}}
		}
	case "location-put":
		if body == nil {
			body = h.Locations[0]
		}
		targetURL = fmt.Sprintf("%s/%s/%s/%s", strings.TrimRight(eps["locations"], "/"), CpoCountry, CpoParty, body.(map[string]any)["id"])
	case "tariff-put":
		if body == nil {
			body = h.Tariffs[0]
		}
		targetURL = fmt.Sprintf("%s/%s/%s/%s", strings.TrimRight(eps["tariffs"], "/"), CpoCountry, CpoParty, body.(map[string]any)["id"])
	case "session-put", "session-patch":
		sid := strOr(spec["session_id"], "SES0001")
		targetURL = fmt.Sprintf("%s/%s/%s/%s", strings.TrimRight(eps["sessions"], "/"), CpoCountry, CpoParty, sid)
		if key == "session-patch" {
			method = http.MethodPatch
			if body == nil {
				body = map[string]any{"kwh": 15.0, "status": "COMPLETED", "last_updated": ocpi.NowISO()}
			}
		} else if body == nil {
			body = map[string]any{"id": sid, "country_code": CpoCountry, "party_id": CpoParty, "kwh": 12.5, "status": "ACTIVE", "last_updated": ocpi.NowISO()}
		}
	case "cdr-post":
		method = http.MethodPost
		targetURL = eps["cdrs"]
		if body == nil {
			body = map[string]any{"id": strOr(spec["cdr_id"], "CDR0001"), "session_id": strOr(spec["session_id"], "SES0001"), "currency": "EUR", "last_updated": ocpi.NowISO()}
		}
	}

	raw, _ := json.Marshal(body)
	reqID := newUUID()
	corrID := newUUID()
	req, _ := http.NewRequest(method, targetURL, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", ocpi.EncodeToken(tok))
	req.Header.Set("X-Request-ID", reqID)
	req.Header.Set("X-Correlation-ID", corrID)
	req.Header.Set("OCPI-from-country-code", CpoCountry)
	req.Header.Set("OCPI-from-party-id", CpoParty)
	req.Header.Set("OCPI-to-country-code", cc)
	req.Header.Set("OCPI-to-party-id", party)

	resp, err := h.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var answer map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&answer)

	var problems []string
	if (resp.StatusCode != 200 && resp.StatusCode != 201) || intVal(answer["status_code"], 0) != ocpi.OK {
		problems = append(problems, "expected HTTP 200/201 and OCPI status_code 1000")
	}
	if resp.Header.Get("X-Request-ID") != reqID {
		problems = append(problems, "x-request-id was not echoed")
	}
	if resp.Header.Get("X-Correlation-ID") != corrID {
		problems = append(problems, "x-correlation-id was not echoed")
	}
	if key == "authorize" && len(problems) == 0 {
		info, _ := answer["data"].(map[string]any)
		if !allowed[strOr(info["allowed"], "")] {
			problems = append(problems, "data.allowed is invalid")
		}
	}
	return map[string]any{"operation": key, "method": method, "url": targetURL, "status": resp.StatusCode, "response": answer, "ok": len(problems) == 0, "problems": problems}, nil
}

func (h *Hub) pageLimit() int {
	if tariffs, ok := h.Profile["tariffs"].(map[string]any); ok {
		if pl, ok := tariffs["pull_limits"].(map[string]any); ok {
			return intVal(pl["max_per_page"], 100)
		}
	}
	return 100
}

func hubRole() map[string]any {
	return map[string]any{"role": "HUB", "party_id": HubParty, "country_code": HubCountry, "business_details": map[string]string{"name": "GIREVE mock"}}
}

func defaultLocations() []map[string]any {
	out := make([]map[string]any, 0, 3)
	for n := 1; n <= 3; n++ {
		updated := fmt.Sprintf("2026-10-%02dT08:00:00Z", 20+n)
		out = append(out, map[string]any{
			"country_code": CpoCountry, "party_id": CpoParty, "id": fmt.Sprintf("LOC%04d", n), "publish": true,
			"name": fmt.Sprintf("Mock station %d", n), "address": fmt.Sprintf("%d rue de l'Exemple", n), "city": "Lyon",
			"postal_code": "69001", "country": "FRA", "coordinates": map[string]any{"latitude": "45.760000", "longitude": "4.840000"},
			"owner": map[string]string{"name": "Mock Owner SAS"}, "operator": map[string]string{"name": "Mock Operator SAS"},
			"time_zone": "Europe/Paris", "gireve_id": fmt.Sprintf("gir-%d", n), "last_updated": updated,
			"evses": []map[string]any{{"uid": fmt.Sprintf("FR*ABC*E%d0001", n), "evse_id": fmt.Sprintf("FR*ABC*E%d0001", n), "status": "AVAILABLE", "last_updated": updated}},
		})
	}
	return out
}

func defaultTariffs() []map[string]any {
	out := make([]map[string]any, 0, 3)
	for n := 1; n <= 3; n++ {
		updated := fmt.Sprintf("2026-10-%02dT08:00:00Z", 20+n)
		out = append(out, map[string]any{
			"country_code": CpoCountry, "party_id": CpoParty, "id": fmt.Sprintf("TAR%03d", n), "currency": "EUR", "type": "REGULAR",
			"elements":  []map[string]any{{"price_components": []map[string]any{{"type": "ENERGY", "price": 0.39, "vat": 20.0, "step_size": 1}}}},
			"gireve_id": fmt.Sprintf("gir-tar-%d", n), "last_updated": updated,
		})
	}
	return out
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func strOr(v any, fallback string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return fallback
}

func intVal(v any, fallback int) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	case string:
		if n, err := strconv.Atoi(x); err == nil {
			return n
		}
	}
	return fallback
}

func toStrSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
