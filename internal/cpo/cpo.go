// Package cpo implements an in-memory OCPI 2.2.1 Charge Point Operator simulator.
package cpo

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/COPUR/EV_PNC_simulator/internal/inject"
	"github.com/COPUR/EV_PNC_simulator/internal/mockcore"
	"github.com/COPUR/EV_PNC_simulator/internal/ocpi"
)

const Version = "2.2.1"

// PendingCDR holds a deferred CDR waiting for late-CDR release.
type PendingCDR struct {
	CDR       map[string]any
	ReleaseAt time.Time
}

// Simulator holds OCPI 2.2.1 CPO state.
type Simulator struct {
	mu               sync.Mutex
	Mock             *mockcore.Mock
	CountryCode      string
	PartyID          string
	BaseURL          string
	BootstrapToken   string
	CpoToken         string
	Registered       bool
	EmspToken        string
	EmspURL          string
	Locations        []map[string]any
	Tariffs          []map[string]any
	Tokens           map[string]map[string]any
	Sessions         map[string]map[string]any
	CDRs             []map[string]any
	LateCDRDelay     time.Duration
	PendingCDRs      []PendingCDR
	idempotentStarts map[string]string
	emittedCDRs      map[string]bool
	seq              int
}

// New constructs a Simulator with default corridor locations and tariffs.
func New(mock *mockcore.Mock, baseURL string) *Simulator {
	if baseURL == "" {
		baseURL = "http://testserver"
	}
	s := &Simulator{
		Mock:           mock,
		CountryCode:    "TR",
		PartyID:        "CPO",
		BaseURL:        strings.TrimRight(baseURL, "/"),
		BootstrapToken: "CPO-TOKEN-A",
		CpoToken:       "CPO-TOKEN-C",
		Tokens:         map[string]map[string]any{},
		Sessions:       map[string]map[string]any{},
	}
	s.Reset()
	return s
}

// Reset restores initial locations, tariffs, and empty session/CDR state.
func (s *Simulator) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Registered = false
	s.EmspToken = ""
	s.EmspURL = ""
	s.Locations = defaultLocations()
	s.Tariffs = defaultTariffs()
	s.Tokens = map[string]map[string]any{}
	s.Sessions = map[string]map[string]any{}
	s.CDRs = nil
	s.LateCDRDelay = 0
	s.PendingCDRs = nil
	s.idempotentStarts = map[string]string{}
	s.emittedCDRs = map[string]bool{}
}

// SetLateCDRDelay configures an optional delay before stopped sessions emit CDRs.
func (s *Simulator) SetLateCDRDelay(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.LateCDRDelay = d
}

// FlushPendingCDRs moves due (or all when force is true) pending CDRs into CDRs idempotently.
func (s *Simulator) FlushPendingCDRs(now time.Time, force bool) []map[string]any {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.PendingCDRs) == 0 {
		return nil
	}
	var remaining []PendingCDR
	var emitted []map[string]any
	for _, p := range s.PendingCDRs {
		if force || !now.Before(p.ReleaseAt) {
			cid, _ := p.CDR["id"].(string)
			if cid != "" && s.emittedCDRs[cid] {
				continue
			}
			if cid != "" {
				s.emittedCDRs[cid] = true
			}
			s.CDRs = append(s.CDRs, p.CDR)
			emitted = append(emitted, p.CDR)
		} else {
			remaining = append(remaining, p)
		}
	}
	s.PendingCDRs = remaining
	return emitted
}

// AuthOK checks the OCPI `Token <tok>` header against active CPO or bootstrap credentials.
func (s *Simulator) AuthOK(authHdr string) bool {
	if !strings.HasPrefix(authHdr, "Token ") {
		return false
	}
	tok := strings.TrimSpace(authHdr[6:])
	s.mu.Lock()
	expected := s.BootstrapToken
	if s.Registered {
		expected = s.CpoToken
	}
	s.mu.Unlock()
	return tok == expected
}

// FindEvse finds a location and EVSE inside the CPO inventory.
func (s *Simulator) FindEvse(locID, evseUID string) (map[string]any, map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.findEvseLocked(locID, evseUID)
}

func (s *Simulator) findEvseLocked(locID, evseUID string) (map[string]any, map[string]any) {
	for _, loc := range s.Locations {
		if loc["id"] != locID {
			continue
		}
		evses, _ := loc["evses"].([]map[string]any)
		if evseUID == "" {
			if len(evses) > 0 {
				return loc, evses[0]
			}
			return loc, nil
		}
		for _, e := range evses {
			if e["uid"] == evseUID {
				return loc, e
			}
		}
	}
	return nil, nil
}

// AuthorizeToken evaluates real-time OCPI token validity at the CPO.
func (s *Simulator) AuthorizeToken(uid, locID string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tok, ok := s.Tokens[uid]; ok {
		if valid, has := tok["valid"].(bool); has && !valid {
			return map[string]any{"allowed": "BLOCKED", "info": map[string]any{"language": "en", "text": "Token blocked"}}
		}
	}
	if locID != "" {
		loc, _ := s.findEvseLocked(locID, "")
		if loc == nil {
			return map[string]any{"allowed": "NOT_ALLOWED", "info": map[string]any{"language": "en", "text": "Unknown location"}}
		}
	}
	return map[string]any{"allowed": "ALLOWED", "authorization_reference": "AUTH-" + uid}
}

// StartSession reserves an AVAILABLE EVSE and opens an ACTIVE session.
func (s *Simulator) StartSession(locID, evseUID string, token map[string]any, authRef string, now time.Time) (string, map[string]any) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ts := now.UTC().Format("2006-01-02T15:04:05Z")

	s.mu.Lock()
	defer s.mu.Unlock()
	if authRef != "" {
		if prevSID, ok := s.idempotentStarts[authRef]; ok {
			if existing, exists := s.Sessions[prevSID]; exists {
				return "ACCEPTED", existing
			}
		}
	}
	loc, evse := s.findEvseLocked(locID, evseUID)
	if loc == nil || evse == nil {
		return "REJECTED", nil
	}
	status, _ := evse["status"].(string)
	if status != "AVAILABLE" && status != "RESERVED" {
		return "REJECTED", nil
	}
	s.seq++
	sid := fmt.Sprintf("SES-%05d", s.seq)
	evse["status"] = "CHARGING"
	evse["last_updated"] = ts

	uidStr, _ := token["uid"].(string)
	cc := strOr(token["country_code"], "TR")
	party := strOr(token["party_id"], "TST")
	ttype := strOr(token["type"], "APP_USER")
	cid := strOr(token["contract_id"], "TR-TST-"+uidStr)
	if authRef == "" {
		authRef = "AUTH-" + sid
	}
	conns, _ := evse["connectors"].([]map[string]any)
	connID := "1"
	if len(conns) > 0 {
		connID = strOr(conns[0]["id"], "1")
	}
	sess := map[string]any{
		"country_code":            loc["country_code"],
		"party_id":                loc["party_id"],
		"id":                      sid,
		"start_date_time":         ts,
		"kwh":                     0.0,
		"cdr_token":               map[string]any{"country_code": cc, "party_id": party, "uid": uidStr, "type": ttype, "contract_id": cid},
		"auth_method":             "COMMAND",
		"authorization_reference": authRef,
		"location_id":             locID,
		"evse_uid":                evseUID,
		"connector_id":            connID,
		"currency":                "TRY",
		"status":                  "ACTIVE",
		"last_updated":            ts,
	}
	s.Sessions[sid] = sess
	if authRef != "" {
		s.idempotentStarts[authRef] = sid
	}
	return "ACCEPTED", sess
}

// StopSession closes an ACTIVE session, releases the EVSE, and emits (or defers) a CDR.
func (s *Simulator) StopSession(sessionID string, kwh float64, durationMin int, unitPriceTL float64, now time.Time) (string, map[string]any) {
	s.mu.Lock()
	delay := s.LateCDRDelay
	s.mu.Unlock()
	res, cdr, _ := s.StopSessionWithDelay(sessionID, kwh, durationMin, unitPriceTL, now, delay)
	return res, cdr
}

// StopSessionWithDelay closes an ACTIVE session and either emits the CDR immediately or defers it by delay.
func (s *Simulator) StopSessionWithDelay(sessionID string, kwh float64, durationMin int, unitPriceTL float64, now time.Time, delay time.Duration) (string, map[string]any, bool) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if unitPriceTL <= 0 {
		unitPriceTL = 8.5
	}
	ts := now.UTC().Format("2006-01-02T15:04:05Z")

	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.Sessions[sessionID]
	if !ok || sess["status"] != "ACTIVE" {
		return "UNKNOWN_SESSION", nil, false
	}
	roundedKwh := math.Round(kwh*1000) / 1000
	sess["status"] = "COMPLETED"
	sess["kwh"] = roundedKwh
	sess["end_date_time"] = ts
	sess["last_updated"] = ts

	_, evse := s.findEvseLocked(strOr(sess["location_id"], ""), strOr(sess["evse_uid"], ""))
	if evse != nil {
		evse["status"] = "AVAILABLE"
		evse["last_updated"] = ts
	}

	energyCost := math.Round(kwh*unitPriceTL*100) / 100
	cdrID := "CDR-" + sessionID
	cdr := map[string]any{
		"country_code":            sess["country_code"],
		"party_id":                sess["party_id"],
		"id":                      cdrID,
		"start_date_time":         sess["start_date_time"],
		"end_date_time":           ts,
		"session_id":              sessionID,
		"cdr_token":               sess["cdr_token"],
		"auth_method":             sess["auth_method"],
		"authorization_reference": sess["authorization_reference"],
		"cdr_location": map[string]any{
			"id":           sess["location_id"],
			"evse_uid":     sess["evse_uid"],
			"connector_id": sess["connector_id"],
		},
		"currency": "TRY",
		"charging_periods": []map[string]any{
			{
				"start_date_time": sess["start_date_time"],
				"dimensions": []map[string]any{
					{"type": "ENERGY", "volume": roundedKwh},
					{"type": "TIME", "volume": float64(durationMin * 60)},
				},
			},
		},
		"total_cost":   map[string]any{"excl_vat": energyCost, "incl_vat": math.Round(energyCost*1.20*100) / 100},
		"total_energy": roundedKwh,
		"total_time":   math.Round(float64(durationMin)/60.0*10000) / 10000,
		"last_updated": ts,
	}
	if delay > 0 {
		s.PendingCDRs = append(s.PendingCDRs, PendingCDR{
			CDR:       cdr,
			ReleaseAt: now.UTC().Add(delay),
		})
		return "ACCEPTED", cdr, true
	}
	if !s.emittedCDRs[cdrID] {
		s.emittedCDRs[cdrID] = true
		s.CDRs = append(s.CDRs, cdr)
	}
	return "ACCEPTED", cdr, false
}

// NewHandler wires OCPI 2.2.1 CPO endpoints plus /_mock admin API into an http.Handler.
func NewHandler(baseURL string) (http.Handler, *Simulator, *mockcore.Mock) {
	mock := mockcore.New("cpo")
	sim := New(mock, baseURL)
	mux := http.NewServeMux()
	v := "/ocpi/" + Version

	knownOps := func() map[string]bool {
		return map[string]bool{
			"versions": true, "version-details": true, "credentials": true,
			"locations-get": true, "tariffs-get": true, "sessions-get": true,
			"cdrs-get": true, "token-authorize": true, "command": true,
		}
	}
	describe := func() map[string]any {
		sim.mu.Lock()
		defer sim.mu.Unlock()
		return map[string]any{
			"ocpi_version": Version,
			"registered":   sim.Registered,
			"locations":    len(sim.Locations),
			"sessions":     len(sim.Sessions),
			"cdrs":         len(sim.CDRs),
			"pending_cdrs": len(sim.PendingCDRs),
		}
	}
	mockcore.MountAdmin(mux, mock, knownOps, describe, sim.Reset)
	mux.HandleFunc("GET /_mock/scenarios", func(w http.ResponseWriter, _ *http.Request) {
		mockcore.WriteJSON(w, http.StatusOK, nil, map[string]any{
			"workflow_id": WorkflowIDPattern,
			"scenarios":   AvailableScenarios(),
		})
	})
	mux.HandleFunc("POST /_mock/scenarios/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		isoHandler, isoSim, _ := NewHandler(sim.BaseURL)
		res, err := RunScenario(isoHandler, isoSim, name)
		if err != nil {
			mockcore.WriteJSON(w, http.StatusBadRequest, nil, map[string]any{"error": err.Error(), "scenario": name})
			return
		}
		mockcore.WriteJSON(w, http.StatusOK, nil, res)
	})
	mux.HandleFunc("POST /_mock/cdrs/flush", func(w http.ResponseWriter, _ *http.Request) {
		emitted := sim.FlushPendingCDRs(time.Now().UTC(), true)
		sim.mu.Lock()
		total := len(sim.CDRs)
		sim.mu.Unlock()
		mockcore.WriteJSON(w, http.StatusOK, nil, map[string]any{
			"emitted":    len(emitted),
			"total_cdrs": total,
		})
	})

	wrap := func(op string, protected bool, fn func(http.ResponseWriter, *http.Request, any, *inject.Rule) (int, map[string]string, any)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var body any
			if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
				raw, _ := io.ReadAll(r.Body)
				if len(raw) > 0 {
					_ = json.Unmarshal(raw, &body)
				}
			}
			params := map[string]string{
				"country_code": r.PathValue("country_code"),
				"party_id":     r.PathValue("party_id"),
				"token_uid":    r.PathValue("token_uid"),
				"command":      r.PathValue("command"),
			}
			rule := mock.Rules.Take(map[string]bool{op: true}, body, params)
			idx := mock.Record(r, op, params, body, rule)
			if protected && !sim.AuthOK(r.Header.Get("Authorization")) {
				raw := mockcore.WriteJSON(w, http.StatusUnauthorized, ocpi.EchoTracingHeaders(r, nil), ocpi.Envelope(nil, 2001, "unauthorized token"))
				mock.Finish(idx, http.StatusUnauthorized, raw)
				return
			}
			if ok, st, hdrs, earlyBody := mockcore.PreResponse(rule); ok {
				raw := mockcore.WriteJSON(w, st, hdrs, earlyBody)
				mock.Finish(idx, st, raw)
				return
			}
			if rule != nil && rule.Do["ocpi_status"] != nil {
				stCode := intVal(rule.Do["ocpi_status"], 2000)
				msg := strOr(rule.Do["message"], "injected ocpi error")
				raw := mockcore.WriteJSON(w, http.StatusOK, ocpi.EchoTracingHeaders(r, nil), ocpi.Envelope(nil, stCode, msg))
				mock.Finish(idx, http.StatusOK, raw)
				return
			}
			st, hdrs, payload := fn(w, r, body, rule)
			raw := mockcore.WriteJSON(w, st, ocpi.EchoTracingHeaders(r, hdrs), payload)
			mock.Finish(idx, st, raw)
		}
	}

	mux.HandleFunc("GET /ocpi/versions", wrap("versions", false, func(_ http.ResponseWriter, _ *http.Request, _ any, _ *inject.Rule) (int, map[string]string, any) {
		return http.StatusOK, nil, ocpi.Envelope([]map[string]string{{"version": Version, "url": sim.BaseURL + v}}, ocpi.OK, "")
	}))
	mux.HandleFunc("GET "+v, wrap("version-details", true, func(_ http.ResponseWriter, _ *http.Request, _ any, _ *inject.Rule) (int, map[string]string, any) {
		mods := []string{"credentials", "locations", "tariffs", "sessions", "cdrs", "tokens", "commands"}
		eps := make([]map[string]string, 0, len(mods))
		for _, m := range mods {
			eps = append(eps, map[string]string{"identifier": m, "role": "SENDER", "url": sim.BaseURL + v + "/" + m})
		}
		return http.StatusOK, nil, ocpi.Envelope(map[string]any{"version": Version, "endpoints": eps}, ocpi.OK, "")
	}))
	credHandler := wrap("credentials", true, func(_ http.ResponseWriter, r *http.Request, body any, _ *inject.Rule) (int, map[string]string, any) {
		sim.mu.Lock()
		defer sim.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			tok := sim.BootstrapToken
			if sim.Registered {
				tok = sim.CpoToken
			}
			return http.StatusOK, nil, ocpi.Envelope(map[string]any{
				"token": tok, "url": sim.BaseURL + "/ocpi/versions",
				"roles": []map[string]string{{"role": "CPO", "party_id": sim.PartyID, "country_code": sim.CountryCode}},
			}, ocpi.OK, "")
		case http.MethodDelete:
			sim.Registered = false
			sim.EmspToken = ""
			return http.StatusOK, nil, ocpi.Envelope(map[string]any{}, ocpi.OK, "")
		default:
			bm, _ := body.(map[string]any)
			tok, _ := bm["token"].(string)
			u, _ := bm["url"].(string)
			if tok == "" || u == "" {
				return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, "token and url are required")
			}
			sim.EmspToken = tok
			sim.EmspURL = u
			sim.Registered = true
			code := http.StatusOK
			if r.Method == http.MethodPost {
				code = http.StatusCreated
			}
			return code, nil, ocpi.Envelope(map[string]any{
				"token": sim.CpoToken, "url": sim.BaseURL + "/ocpi/versions",
				"roles": []map[string]string{{"role": "CPO", "party_id": sim.PartyID, "country_code": sim.CountryCode}},
			}, ocpi.OK, "")
		}
	})
	mux.HandleFunc("GET "+v+"/credentials", credHandler)
	mux.HandleFunc("POST "+v+"/credentials", credHandler)
	mux.HandleFunc("PUT "+v+"/credentials", credHandler)
	mux.HandleFunc("DELETE "+v+"/credentials", credHandler)

	pull := func(rows []map[string]any, r *http.Request) (int, map[string]string, any) {
		win, errMsg := ocpi.Window(r, rows, 0)
		if errMsg != "" {
			return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, errMsg)
		}
		chunk, hdrs, perr := ocpi.Paginate(r, win, 100)
		if perr != nil {
			return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, perr.Error())
		}
		return http.StatusOK, hdrs, ocpi.Envelope(chunk, ocpi.OK, "")
	}
	mux.HandleFunc("GET "+v+"/locations", wrap("locations-get", true, func(_ http.ResponseWriter, r *http.Request, _ any, _ *inject.Rule) (int, map[string]string, any) {
		sim.mu.Lock()
		rows := append([]map[string]any(nil), sim.Locations...)
		sim.mu.Unlock()
		return pull(rows, r)
	}))
	mux.HandleFunc("GET "+v+"/tariffs", wrap("tariffs-get", true, func(_ http.ResponseWriter, r *http.Request, _ any, _ *inject.Rule) (int, map[string]string, any) {
		sim.mu.Lock()
		rows := append([]map[string]any(nil), sim.Tariffs...)
		sim.mu.Unlock()
		return pull(rows, r)
	}))
	mux.HandleFunc("GET "+v+"/sessions", wrap("sessions-get", true, func(_ http.ResponseWriter, r *http.Request, _ any, _ *inject.Rule) (int, map[string]string, any) {
		sim.mu.Lock()
		rows := make([]map[string]any, 0, len(sim.Sessions))
		for _, v := range sim.Sessions {
			rows = append(rows, v)
		}
		sim.mu.Unlock()
		return pull(rows, r)
	}))
	mux.HandleFunc("GET "+v+"/cdrs", wrap("cdrs-get", true, func(_ http.ResponseWriter, r *http.Request, _ any, _ *inject.Rule) (int, map[string]string, any) {
		sim.FlushPendingCDRs(time.Now().UTC(), false)
		sim.mu.Lock()
		rows := append([]map[string]any(nil), sim.CDRs...)
		sim.mu.Unlock()
		return pull(rows, r)
	}))
	mux.HandleFunc("POST "+v+"/tokens/{country_code}/{party_id}/{token_uid}/authorize", wrap("token-authorize", true, func(_ http.ResponseWriter, r *http.Request, body any, _ *inject.Rule) (int, map[string]string, any) {
		bm, _ := body.(map[string]any)
		locID := ""
		if bm != nil {
			locID, _ = bm["location_id"].(string)
		}
		return http.StatusOK, nil, ocpi.Envelope(sim.AuthorizeToken(r.PathValue("token_uid"), locID), ocpi.OK, "")
	}))
	mux.HandleFunc("POST "+v+"/commands/{command}", wrap("command", true, func(_ http.ResponseWriter, r *http.Request, body any, rule *inject.Rule) (int, map[string]string, any) {
		bm, ok := body.(map[string]any)
		if !ok {
			return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, "missing command payload")
		}
		if rule != nil && rule.Do["command_result"] != nil {
			return http.StatusOK, nil, ocpi.Envelope(map[string]any{"result": rule.Do["command_result"], "timeout": 30}, ocpi.OK, "")
		}
		cmd := r.PathValue("command")
		switch cmd {
		case "START_SESSION":
			tok, _ := bm["token"].(map[string]any)
			locID, _ := bm["location_id"].(string)
			evseUID, _ := bm["evse_uid"].(string)
			authRef, _ := bm["authorization_reference"].(string)
			if tok == nil || locID == "" || evseUID == "" {
				return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, "token, location_id, and evse_uid are required")
			}
			res, sess := sim.StartSession(locID, evseUID, tok, authRef, time.Time{})
			var sid any
			if sess != nil {
				sid = sess["id"]
			}
			return http.StatusOK, nil, ocpi.Envelope(map[string]any{"result": res, "timeout": 30, "session_id": sid}, ocpi.OK, "")
		case "STOP_SESSION":
			sid, _ := bm["session_id"].(string)
			if sid == "" {
				return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, "session_id is required")
			}
			kwh := 32.5
			if fv, ok := bm["kwh"].(float64); ok {
				kwh = fv
			}
			dur := intVal(bm["duration_minutes"], 25)
			sim.mu.Lock()
			delay := sim.LateCDRDelay
			sim.mu.Unlock()
			if ms := intVal(bm["cdr_delay_ms"], 0); ms > 0 {
				delay = time.Duration(ms) * time.Millisecond
			}
			if rule != nil {
				if ms := intVal(rule.Do["late_cdr_delay_ms"], 0); ms > 0 {
					delay = time.Duration(ms) * time.Millisecond
				}
			}
			res, cdr, deferred := sim.StopSessionWithDelay(sid, kwh, dur, 8.5, time.Time{}, delay)
			var cid any
			cdrStatus := "EMITTED"
			if deferred {
				cdrStatus = "PENDING"
			} else if cdr != nil {
				cid = cdr["id"]
			}
			return http.StatusOK, nil, ocpi.Envelope(map[string]any{"result": res, "timeout": 30, "cdr_id": cid, "cdr_status": cdrStatus}, ocpi.OK, "")
		default:
			return http.StatusOK, nil, ocpi.Envelope(nil, ocpi.InvalidParameters, "unsupported command "+cmd)
		}
	}))

	return mux, sim, mock
}

func defaultLocations() []map[string]any {
	ts := "2026-10-25T08:00:00Z"
	return []map[string]any{
		{
			"country_code": "TR", "party_id": "ZES", "id": "LOC-BOLU-01", "publish": true,
			"name": "Bolu Highway Oksijen", "address": "TEM Otoyolu Km 230", "city": "Bolu", "country": "TUR",
			"coordinates": map[string]any{"latitude": "40.7350", "longitude": "31.6061"},
			"evses": []map[string]any{
				{
					"uid": "TR*ZES*E30001", "evse_id": "TR*ZES*E30001", "status": "AVAILABLE",
					"capabilities": []string{"ISO_15118_2_PLUG_AND_CHARGE", "REMOTE_START_STOP_CAPABLE"},
					"connectors": []map[string]any{
						{"id": "1", "standard": "IEC_62196_T2_COMBO", "format": "CABLE", "power_type": "DC",
							"max_voltage": 920, "max_amperage": 400, "max_electric_power": 180000,
							"tariff_ids": []string{"TAR-TR-DC-180"}, "last_updated": ts},
					},
					"last_updated": ts,
				},
			},
			"time_zone": "Europe/Istanbul", "last_updated": ts,
		},
		{
			"country_code": "TR", "party_id": "TRG", "id": "LOC-SAKARYA-01", "publish": true,
			"name": "Sakarya Oksijen", "address": "Anadolu Otoyolu Km 125", "city": "Sakarya", "country": "TUR",
			"coordinates": map[string]any{"latitude": "40.7569", "longitude": "30.3783"},
			"evses": []map[string]any{
				{
					"uid": "TR*TRG*E30002", "evse_id": "TR*TRG*E30002", "status": "AVAILABLE",
					"capabilities": []string{"REMOTE_START_STOP_CAPABLE"},
					"connectors": []map[string]any{
						{"id": "1", "standard": "IEC_62196_T2_COMBO", "format": "CABLE", "power_type": "DC",
							"max_voltage": 920, "max_amperage": 400, "max_electric_power": 300000,
							"tariff_ids": []string{"TAR-TR-DC-300"}, "last_updated": ts},
					},
					"last_updated": ts,
				},
			},
			"time_zone": "Europe/Istanbul", "last_updated": ts,
		},
	}
}

func defaultTariffs() []map[string]any {
	ts := "2026-10-25T08:00:00Z"
	return []map[string]any{
		{
			"country_code": "TR", "party_id": "ZES", "id": "TAR-TR-DC-180", "currency": "TRY",
			"elements":     []map[string]any{{"price_components": []map[string]any{{"type": "ENERGY", "price": 8.5, "vat": 20.0, "step_size": 1}}}},
			"last_updated": ts,
		},
		{
			"country_code": "TR", "party_id": "TRG", "id": "TAR-TR-DC-300", "currency": "TRY",
			"elements":     []map[string]any{{"price_components": []map[string]any{{"type": "ENERGY", "price": 9.2, "vat": 20.0, "step_size": 1}}}},
			"last_updated": ts,
		},
	}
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
	default:
		return fallback
	}
}
