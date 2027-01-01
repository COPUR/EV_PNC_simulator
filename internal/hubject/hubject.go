// Package hubject implements the Hubject OICP 2.3 (EMP) + OPCP 1.0 contract-driven mock HTTP server.
package hubject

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
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/COPUR/EV_PNC_simulator/internal/contracts"
	"github.com/COPUR/EV_PNC_simulator/internal/mockcore"
	"github.com/COPUR/EV_PNC_simulator/internal/schema"
)

const (
	EmpFile      = "hubject-oicp-2.3-emp.openapi.yaml"
	ProfileFile  = "hubject-oicp-2.3-emp.profile.yaml"
	EventsFile   = "hubject-opcp-events.asyncapi.yaml"
	WebhooksFile = "hubject-opcp-webhooks.mo.openapi.json"
)

var OpcpFiles = map[string]string{
	"ccp":      "hubject-opcp-ccp.mo.openapi.json",
	"cps":      "hubject-opcp-cps.mo.openapi.json",
	"est":      "hubject-opcp-est.mo.openapi.json",
	"pcp":      "hubject-opcp-pcp.mo.openapi.json",
	"rcp":      "hubject-opcp-rcp.mo.openapi.json",
	"webhooks": "hubject-opcp-webhooks.mo.openapi.json",
}

var oicpKeys = map[string]string{
	"eroamingauthorizestart_v2.1":                  "authorize-start",
	"eroamingauthorizestop_v2.1":                   "authorize-stop",
	"eroamingauthorizeremotestart_v2.1":            "remote-start",
	"eroamingauthorizeremotestop_v2.1":             "remote-stop",
	"eroamingchargedetailrecord_v2.2":              "cdr-push",
	"eroaminggetchargedetailrecords_v2.2":          "cdr-pull",
	"eroamingpushauthenticationdata_v2.1":          "auth-data-push",
	"eroamingauthorizeremotereservationstart_v1.1": "reservation-start",
	"eroamingauthorizeremotereservationstop_v1":    "reservation-stop",
	"eroamingpullevsedata_v2.3":                    "evse-data-pull",
	"eroamingpullevsestatus_v2.1":                  "evse-status-pull",
	"eroamingpullpricingproductdata_v1.0":          "pricing-products-pull",
	"eroamingpullevsepricing_v1.0":                 "evse-pricing-pull",
	"eroamingchargingnotifications_v1.1":           "charging-notifications",
}

var aupNames = map[string]string{
	"evse-data-pull":         "PullEVSEData",
	"evse-status-pull":       "PullEVSEStatus",
	"remote-start":           "AuthorizeRemoteStart",
	"remote-stop":            "AuthorizeRemoteStop",
	"cdr-pull":               "GetChargeDetailRecords",
	"evse-pricing-pull":      "PullEVSEPricing",
	"pricing-products-pull":  "PullPricingProductData",
	"charging-notifications": "ChargingNotifications",
}

var signatureHeaders = []string{"X-Hubject-Signature", "X-Operator-Signature", "payload-signature"}
var reStatusRow = regexp.MustCompile(`\|\s*(\d{3})\s*\|\s*([^|]+?)\s*\|`)
var rePathParam = regexp.MustCompile(`\{([^}]+)\}`)

// ExtractPathParams extracts OpenAPI path parameters from a Go 1.22+ ServeMux request.
func ExtractPathParams(template string, r *http.Request) map[string]string {
	matches := rePathParam.FindAllStringSubmatch(template, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make(map[string]string, len(matches))
	for _, m := range matches {
		orig := m[1]
		norm := strings.ReplaceAll(orig, "-", "_")
		if val := r.PathValue(norm); val != "" {
			out[orig] = val
			if norm != orig {
				out[norm] = val
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// OicpOp represents one operation extracted from the pinned EMP OICP contract.
type OicpOp struct {
	Key            string
	OperationID    string
	Path           string
	Role           string // "served" | "driven"
	RequestSchema  any
	ResponseSchema any
}

// OpcpOp represents one operation extracted from the pinned OPCP OpenAPI contracts.
type OpcpOp struct {
	Service     string
	OperationID string
	Method      string
	Path        string
	Responses   map[string]any
	DocName     string
}

// Evse represents one synthetic corridor EVSE in the Hubject mock world.
type Evse struct {
	ID           string
	OperatorID   string
	Compatible   bool
	OutOfService bool
	SessionID    string
	ReservedBy   string
}

// Status reports OICP EVSE status.
func (e *Evse) Status() string {
	if e.OutOfService {
		return "OutOfService"
	}
	if e.SessionID != "" {
		return "Occupied"
	}
	if e.ReservedBy != "" {
		return "Reserved"
	}
	return "Available"
}

// Session represents an active or completed OICP session.
type Session struct {
	ID             string
	EvseID         string
	ProviderID     string
	Identification map[string]any
	Started        time.Time
	Stopped        *time.Time
	EnergyKwh      float64
}

// Options configures optional enforcement flags on Hubject Mock server.
type Options struct {
	EnforceAUP  bool
	RequireAuth bool
	HTTPClient  *http.Client
	Clock       func() time.Time
}

// State exposes mutable Hubject world, OICP codes, and OPCP webhook registry.
type State struct {
	mu           sync.Mutex
	Store        *contracts.Store
	Mock         *mockcore.Mock
	Evses        map[string]*Evse
	Sessions     map[string]*Session
	Reservations map[string]string
	Codes        map[string]string
	EmpDoc       map[string]any
	OpcpDocs     map[string]map[string]any
	OicpOps      []OicpOp
	OpcpOps      []OpcpOp
	Limits       map[string]int
	Windows      map[string][2]int64 // AUP name -> [minute, count]
	Endpoints    map[string]map[string]any
	EnabledEvts  map[string]bool
	EventTypes   map[string]bool
	Opts         Options
}

// NewHandler constructs the Hubject OICP 2.3 + OPCP 1.0 http.Handler from pinned contracts.
func NewHandler(store *contracts.Store, opts Options) (http.Handler, *State, error) {
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}

	empDoc, err := store.Source(EmpFile)
	if err != nil {
		return nil, nil, err
	}
	profDoc, err := store.Profile(ProfileFile)
	if err != nil {
		return nil, nil, err
	}
	codes, err := parseStatusCodes(empDoc)
	if err != nil {
		return nil, nil, err
	}
	oicpOps, err := loadOicpOps(empDoc)
	if err != nil {
		return nil, nil, err
	}

	opcpDocs := map[string]map[string]any{}
	var opcpOps []OpcpOp
	for svc, fname := range OpcpFiles {
		doc, serr := store.Source(fname)
		if serr != nil {
			return nil, nil, serr
		}
		opcpDocs[fname] = doc
		paths, _ := doc["paths"].(map[string]any)
		for p, rawItem := range paths {
			item, _ := rawItem.(map[string]any)
			for _, m := range []string{"get", "post", "put", "delete"} {
				if rawOp, ok := item[m].(map[string]any); ok {
					oid, _ := rawOp["operationId"].(string)
					resps, _ := rawOp["responses"].(map[string]any)
					opcpOps = append(opcpOps, OpcpOp{
						Service:     svc,
						OperationID: oid,
						Method:      strings.ToUpper(m),
						Path:        p,
						Responses:   resps,
						DocName:     fname,
					})
				}
			}
		}
	}

	limits := map[string]int{}
	if rl, ok := profDoc["rate_limits_per_minute"].(map[string]any); ok {
		if vals, ok := rl["values"].(map[string]any); ok {
			for k, v := range vals {
				if n, ok := toInt(v); ok {
					limits[k] = n
				}
			}
		}
	}

	regEvts := extractRegistrableEvents(opcpDocs[WebhooksFile])
	allEvts := map[string]bool{}
	for k := range regEvts {
		allEvts[k] = true
	}
	if evDoc, perr := store.Profile(EventsFile); perr == nil {
		if comps, ok := evDoc["components"].(map[string]any); ok {
			if msgs, ok := comps["messages"].(map[string]any); ok {
				for _, mv := range msgs {
					mm, _ := mv.(map[string]any)
					if pl, ok := mm["payload"].(map[string]any); ok {
						if props, ok := pl["properties"].(map[string]any); ok {
							if et, ok := props["eventType"].(map[string]any); ok {
								for _, ev := range toStrSlice(et["enum"]) {
									allEvts[ev] = true
								}
							}
						}
					}
				}
			}
		}
	}

	st := &State{
		Store:        store,
		Mock:         mockcore.New("hubject"),
		Reservations: map[string]string{},
		Codes:        codes,
		EmpDoc:       empDoc,
		OpcpDocs:     opcpDocs,
		OicpOps:      oicpOps,
		OpcpOps:      opcpOps,
		Limits:       limits,
		Windows:      map[string][2]int64{},
		Endpoints:    map[string]map[string]any{},
		EnabledEvts:  regEvts,
		EventTypes:   allEvts,
		Opts:         opts,
	}
	st.Reset()

	mux := http.NewServeMux()
	knownOps := func() map[string]bool {
		m := map[string]bool{}
		for _, o := range st.OicpOps {
			m[o.Key] = true
			m[o.OperationID] = true
		}
		for _, o := range st.OpcpOps {
			m[o.OperationID] = true
			m[o.Service+":"+o.OperationID] = true
		}
		return m
	}
	describe := func() map[string]any {
		cSums := map[string]string{}
		if s, err := store.SourceSHA256(EmpFile); err == nil {
			cSums[EmpFile] = s
		}
		for _, f := range OpcpFiles {
			if s, err := store.SourceSHA256(f); err == nil {
				cSums[f] = s
			}
		}
		var served, driven []string
		for _, o := range st.OicpOps {
			if o.Role == "served" {
				served = append(served, o.Key)
			} else {
				driven = append(driven, o.Key)
			}
		}
		opcpList := make([]string, 0, len(st.OpcpOps))
		seenOpcp := map[string]bool{}
		for _, o := range st.OpcpOps {
			if !seenOpcp[o.OperationID] {
				seenOpcp[o.OperationID] = true
				opcpList = append(opcpList, o.OperationID)
			}
		}
		sort.Strings(opcpList)
		return map[string]any{
			"contracts":     cSums,
			"oicp":          map[string]any{"served": served, "driven": driven},
			"opcp":          opcpList,
			"aup_enforced":  opts.EnforceAUP,
			"auth_required": opts.RequireAuth,
		}
	}
	mockcore.MountAdmin(mux, st.Mock, knownOps, describe, st.Reset)

	// Extra admin routes
	mux.HandleFunc("GET /_mock/status-codes", func(w http.ResponseWriter, r *http.Request) {
		mockcore.WriteJSON(w, http.StatusOK, nil, st.Codes)
	})
	mux.HandleFunc("GET /_mock/evses", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		var out []map[string]any
		for _, e := range st.Evses {
			out = append(out, map[string]any{
				"id": e.ID, "operator_id": e.OperatorID, "compatible": e.Compatible,
				"out_of_service": e.OutOfService, "status": e.Status(),
			})
		}
		st.mu.Unlock()
		mockcore.WriteJSON(w, http.StatusOK, nil, out)
	})
	mux.HandleFunc("PUT /_mock/evses/{evse_id}", func(w http.ResponseWriter, r *http.Request) {
		var spec map[string]any
		if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
			mockcore.WriteJSON(w, http.StatusBadRequest, nil, map[string]any{"error": err.Error()})
			return
		}
		id := r.PathValue("evse_id")
		st.mu.Lock()
		evse, exists := st.Evses[id]
		if !exists {
			evse = &Evse{ID: id, OperatorID: strOr(spec["operator_id"], "TR*ZES"), Compatible: true}
			st.Evses[id] = evse
		}
		if v, ok := spec["compatible"].(bool); ok {
			evse.Compatible = v
		}
		if v, ok := spec["out_of_service"].(bool); ok {
			evse.OutOfService = v
		}
		out := map[string]any{
			"id": evse.ID, "operator_id": evse.OperatorID, "compatible": evse.Compatible,
			"out_of_service": evse.OutOfService, "status": evse.Status(),
		}
		st.mu.Unlock()
		mockcore.WriteJSON(w, http.StatusOK, nil, out)
	})
	mux.HandleFunc("GET /_mock/sessions", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		rows := make([]map[string]any, 0, len(st.Sessions))
		for _, s := range st.Sessions {
			rows = append(rows, map[string]any{
				"id": s.ID, "evse_id": s.EvseID, "provider_id": s.ProviderID, "stopped": s.Stopped != nil,
			})
		}
		st.mu.Unlock()
		mockcore.WriteJSON(w, http.StatusOK, nil, rows)
	})
	mux.HandleFunc("POST /_mock/drive/{key}", func(w http.ResponseWriter, r *http.Request) {
		var spec map[string]any
		_ = json.NewDecoder(r.Body).Decode(&spec)
		target, _ := spec["target"].(string)
		if target == "" {
			mockcore.WriteJSON(w, http.StatusUnprocessableEntity, nil, map[string]any{"error": "`target` is required"})
			return
		}
		key := r.PathValue("key")
		op := st.oicpByKey(key)
		if op == nil || op.Role != "driven" {
			mockcore.WriteJSON(w, http.StatusNotFound, nil, map[string]any{"error": fmt.Sprintf("%q is not driven", key)})
			return
		}
		res, code, err := st.driveOicp(op, spec)
		if err != nil {
			mockcore.WriteJSON(w, http.StatusBadGateway, nil, map[string]any{"error": err.Error()})
			return
		}
		_ = code
		mockcore.WriteJSON(w, http.StatusOK, nil, res)
	})
	mux.HandleFunc("POST /_mock/webhooks/{endpoint_id}/emit", func(w http.ResponseWriter, r *http.Request) {
		var spec map[string]any
		_ = json.NewDecoder(r.Body).Decode(&spec)
		evType, _ := spec["event_type"].(string)
		if !st.EventTypes[evType] {
			mockcore.WriteJSON(w, http.StatusUnprocessableEntity, nil, map[string]any{"error": "unknown event_type"})
			return
		}
		epID := r.PathValue("endpoint_id")
		hdr := strOr(spec["signature_header"], signatureHeaders[0])
		if hdr != signatureHeaders[0] && hdr != signatureHeaders[1] && hdr != signatureHeaders[2] {
			mockcore.WriteJSON(w, http.StatusUnprocessableEntity, nil, map[string]any{"error": "invalid signature_header"})
			return
		}
		st.mu.Lock()
		ep, exists := st.Endpoints[epID]
		st.mu.Unlock()
		if !exists {
			mockcore.WriteJSON(w, http.StatusNotFound, nil, map[string]any{"error": "no such endpoint"})
			return
		}
		corrupt, _ := spec["corrupt_signature"].(bool)
		payload, _ := spec["payload"].(map[string]any)
		if payload == nil {
			payload = map[string]any{}
		}
		env := map[string]any{
			"timestamp":          st.Opts.Clock().Format("2006-01-02T15:04:05.000Z"),
			"eventId":            newUUID(),
			"eventType":          evType,
			"xsdMsgDefNamespace": "urn:iso:15118:2:2013:MsgDef",
			"payload":            payload,
		}
		raw, _ := json.Marshal(env)
		sig := SignWebhook(strOr(ep["secret"], ""), raw)
		if corrupt {
			if strings.HasSuffix(sig, "0000") {
				sig = sig[:len(sig)-4] + "ffff"
			} else {
				sig = sig[:len(sig)-4] + "0000"
			}
		}
		req, _ := http.NewRequest(http.MethodPost, strOr(ep["url"], ""), bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(hdr, sig)
		resp, derr := st.Opts.HTTPClient.Do(req)
		if derr != nil {
			mockcore.WriteJSON(w, http.StatusBadGateway, nil, map[string]any{"error": derr.Error()})
			return
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		resp.Body.Close()
		mockcore.WriteJSON(w, http.StatusOK, nil, map[string]any{
			"sent": env, "signature_header": hdr, "status": resp.StatusCode, "response_body": string(respBody),
		})
	})
	mux.HandleFunc("GET /_mock/webhooks/{endpoint_id}/secret", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		ep, exists := st.Endpoints[r.PathValue("endpoint_id")]
		st.mu.Unlock()
		if !exists {
			mockcore.WriteJSON(w, http.StatusNotFound, nil, map[string]any{"error": "no such endpoint"})
			return
		}
		mockcore.WriteJSON(w, http.StatusOK, nil, map[string]any{"secret": ep["secret"]})
	})

	// Register served OICP routes
	for _, op := range st.OicpOps {
		if op.Role == "served" {
			o := op
			mux.HandleFunc("POST "+o.Path, st.oicpHandler(o))
		}
	}

	// Register OPCP routes (sort literal routes before parameter-prefixed routes like /{tenant}/...)
	sortedOpcp := append([]OpcpOp(nil), st.OpcpOps...)
	sort.SliceStable(sortedOpcp, func(i, j int) bool {
		return strings.HasPrefix(sortedOpcp[i].Path, "/{") && !strings.HasPrefix(sortedOpcp[j].Path, "/{")
	})
	registeredPaths := map[string]bool{}
	for _, op := range sortedOpcp {
		o := op
		goPath := strings.ReplaceAll(strings.TrimSuffix(o.Path, "/"), "-", "_")
		// Retain hyphens in literal segments while only converting path param names {foo-bar} -> {foo_bar}
		goPath = normalizeRouteParams(o.Path)
		for _, pathVariant := range []string{goPath, strings.TrimSuffix(goPath, "/")} {
			key := o.Method + " " + pathVariant
			if pathVariant == "" || registeredPaths[key] {
				continue
			}
			registeredPaths[key] = true
			mux.HandleFunc(key, st.opcpHandler(o))
		}
	}

	return mux, st, nil
}

// Reset restores initial EVSEs and clears sessions/reservations/webhooks/AUP counters.
func (st *State) Reset() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.Evses = map[string]*Evse{
		"TR*ZES*E10001": {ID: "TR*ZES*E10001", OperatorID: "TR*ZES", Compatible: true},
		"TR*ZES*E10002": {ID: "TR*ZES*E10002", OperatorID: "TR*ZES", Compatible: false},
		"TR*ZES*E10003": {ID: "TR*ZES*E10003", OperatorID: "TR*ZES", Compatible: true, OutOfService: true},
		"TR*TRG*E20001": {ID: "TR*TRG*E20001", OperatorID: "TR*TRG", Compatible: true},
	}
	st.Sessions = map[string]*Session{}
	st.Reservations = map[string]string{}
	st.Windows = map[string][2]int64{}
	st.Endpoints = map[string]map[string]any{}
}

// SignWebhook computes HMAC-SHA256 hex digest with "sha256=" prefix.
func SignWebhook(secret string, raw []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhook performs constant-time signature validation.
func VerifyWebhook(secret string, raw []byte, header string) bool {
	return hmac.Equal([]byte(SignWebhook(secret, raw)), []byte(header))
}

func (st *State) oicpHandler(op OicpOp) http.HandlerFunc {
	ignoreReq := map[string]bool{}
	if op.OperationID == "eRoamingAuthorizeRemoteStart_v2.1" {
		ignoreReq["SessionID"] = true
	}
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				idx := st.Mock.Record(r, op.Key, nil, string(raw), nil)
				resp := mockcore.WriteJSON(w, http.StatusBadRequest, nil, st.oicpFailure(op, "022", "", "body is not JSON"))
				st.Mock.Finish(idx, http.StatusBadRequest, resp)
				return
			}
		} else {
			body = map[string]any{}
		}
		pathParams := ExtractPathParams(op.Path, r)
		rule := st.Mock.Rules.Take(map[string]bool{op.Key: true, op.OperationID: true}, body, pathParams)
		idx := st.Mock.Record(r, op.Key, pathParams, body, rule)
		if ok, code, hdrs, early := mockcore.PreResponse(rule); ok {
			resp := mockcore.WriteJSON(w, code, hdrs, early)
			st.Mock.Finish(idx, code, resp)
			return
		}
		if rule != nil && rule.Do["status_code"] != nil {
			sc := strOr(rule.Do["status_code"], "022")
			if _, known := st.Codes[sc]; !known {
				resp := mockcore.WriteJSON(w, http.StatusUnprocessableEntity, nil, map[string]any{"error": fmt.Sprintf("unknown OICP status_code %q", sc)})
				st.Mock.Finish(idx, http.StatusUnprocessableEntity, resp)
				return
			}
			desc := strOr(rule.Do["description"], "")
			info := strOr(rule.Do["additional_info"], "")
			resp := mockcore.WriteJSON(w, http.StatusOK, nil, st.oicpFailure(op, sc, desc, info))
			st.Mock.Finish(idx, http.StatusOK, resp)
			return
		}
		if wait := st.overLimit(op); wait > 0 {
			resp := mockcore.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"Retry-After": fmt.Sprintf("%d", wait)}, map[string]any{"message": "Too Many Requests"})
			st.Mock.Finish(idx, http.StatusTooManyRequests, resp)
			return
		}
		if errs := schema.Validate(st.EmpDoc, op.RequestSchema, body, ignoreReq); len(errs) > 0 {
			resp := mockcore.WriteJSON(w, http.StatusBadRequest, nil, st.oicpFailure(op, "022", "", strings.Join(errs, "; ")))
			st.Mock.Finish(idx, http.StatusBadRequest, resp)
			return
		}
		out := st.oicpBehave(op, body, r)
		resp := mockcore.WriteJSON(w, http.StatusOK, nil, out)
		st.Mock.Finish(idx, http.StatusOK, resp)
	}
}

func (st *State) oicpBehave(op OicpOp, body map[string]any, r *http.Request) any {
	st.mu.Lock()
	defer st.mu.Unlock()
	switch op.Key {
	case "remote-start":
		evseID, _ := body["EvseID"].(string)
		provID, _ := body["ProviderID"].(string)
		ident, _ := body["Identification"].(map[string]any)
		evse := st.Evses[evseID]
		if evse == nil {
			return st.oicpFailure(op, "603", "", "")
		}
		if !evse.Compatible {
			return st.oicpFailure(op, "604", "", "")
		}
		if evse.OutOfService {
			return st.oicpFailure(op, "700", "", "")
		}
		if evse.SessionID != "" {
			return st.oicpFailure(op, "602", "", "")
		}
		if evse.ReservedBy != "" && evse.ReservedBy != provID {
			return st.oicpFailure(op, "601", "", "")
		}
		sid := newUUID()
		st.Sessions[sid] = &Session{ID: sid, EvseID: evseID, ProviderID: provID, Identification: ident, Started: st.Opts.Clock(), EnergyKwh: 10.0}
		evse.SessionID = sid
		out := st.oicpOK(op)
		out["SessionID"] = sid
		return out
	case "remote-stop":
		sid, _ := body["SessionID"].(string)
		s := st.Sessions[sid]
		if s == nil || s.Stopped != nil {
			return st.oicpFailure(op, "400", "", "")
		}
		now := st.Opts.Clock()
		s.Stopped = &now
		if e := st.Evses[s.EvseID]; e != nil && e.SessionID == sid {
			e.SessionID = ""
		}
		out := st.oicpOK(op)
		out["SessionID"] = sid
		return out
	case "reservation-start":
		evseID, _ := body["EvseID"].(string)
		provID, _ := body["ProviderID"].(string)
		evse := st.Evses[evseID]
		if evse == nil {
			return st.oicpFailure(op, "603", "", "")
		}
		if evse.SessionID != "" || evse.ReservedBy != "" {
			return st.oicpFailure(op, "601", "", "")
		}
		sid := newUUID()
		evse.ReservedBy = provID
		st.Reservations[sid] = evse.ID
		out := st.oicpOK(op)
		out["SessionID"] = sid
		return out
	case "cdr-pull":
		wanted, _ := body["SessionID"].(string)
		fromStr, _ := body["From"].(string)
		toStr, _ := body["To"].(string)
		var rows []any
		for _, s := range st.Sessions {
			if s.Stopped == nil || (wanted != "" && s.ID != wanted) {
				continue
			}
			ts := isoMs(*s.Stopped)
			if ts < fromStr || ts > toStr {
				continue
			}
			rows = append(rows, map[string]any{
				"SessionID": s.ID, "EvseID": s.EvseID, "Identification": s.Identification,
				"SessionStart": isoMs(s.Started), "ChargingStart": isoMs(s.Started.Add(10 * time.Second)),
				"ChargingEnd": ts, "SessionEnd": ts, "ConsumedEnergy": s.EnergyKwh,
			})
		}
		return st.oicpPage(op, rows, r)
	case "evse-data-pull":
		rows := make([]any, 0, len(st.Evses))
		for _, e := range st.Evses {
			rows = append(rows, map[string]any{
				"EvseID": e.ID, "OperatorID": e.OperatorID, "IsHubjectCompatible": e.Compatible,
			})
		}
		return st.oicpPage(op, rows, r)
	case "evse-status-pull":
		byOp := map[string][]map[string]any{}
		for _, e := range st.Evses {
			byOp[e.OperatorID] = append(byOp[e.OperatorID], map[string]any{
				"EvseID": e.ID, "EvseStatus": e.Status(),
			})
		}
		opList := make([]map[string]any, 0, len(byOp))
		for opID, recs := range byOp {
			opList = append(opList, map[string]any{"OperatorID": opID, "EvseStatusRecord": recs})
		}
		return map[string]any{"EvseStatuses": map[string]any{"OperatorEvseStatus": opList}}
	default:
		return st.oicpOK(op)
	}
}

func (st *State) oicpPage(op OicpOp, rows []any, r *http.Request) map[string]any {
	size := 20
	if sv := r.URL.Query().Get("size"); sv != "" {
		_, _ = fmt.Sscanf(sv, "%d", &size)
	}
	if size < 1 {
		size = 1
	} else if size > 2000 {
		size = 2000
	}
	num := 0
	if nv := r.URL.Query().Get("page"); nv != "" {
		_, _ = fmt.Sscanf(nv, "%d", &num)
	}
	if num < 0 {
		num = 0
	}
	start := num * size
	if start > len(rows) {
		start = len(rows)
	}
	end := start + size
	if end > len(rows) {
		end = len(rows)
	}
	chunk := rows[start:end]
	if chunk == nil {
		chunk = []any{}
	}
	totalPages := (len(rows) + size - 1) / size
	if totalPages < 1 {
		totalPages = 1
	}
	out := st.oicpOK(op)
	out["content"] = chunk
	out["number"] = num
	out["size"] = size
	out["totalElements"] = len(rows)
	out["totalPages"] = totalPages
	out["first"] = num == 0
	out["last"] = num >= totalPages-1
	out["numberOfElements"] = len(chunk)
	return out
}

func (st *State) oicpOK(op OicpOp) map[string]any {
	out, _ := schema.Sample(st.EmpDoc, op.ResponseSchema, 0, "StatusCode").(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	props := st.responseProps(op)
	if props["Result"] {
		out["Result"] = true
	}
	if props["AuthorizationStatus"] {
		out["AuthorizationStatus"] = "Authorized"
	}
	if props["StatusCode"] {
		out["StatusCode"] = map[string]any{"Code": "000", "Description": strOr(st.Codes["000"], "Success"), "AdditionalInfo": "Success"}
	}
	return out
}

func (st *State) oicpFailure(op OicpOp, code, desc, info string) map[string]any {
	out, _ := schema.Sample(st.EmpDoc, op.ResponseSchema, 0, "StatusCode").(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	props := st.responseProps(op)
	if props["Result"] {
		out["Result"] = false
	}
	if props["AuthorizationStatus"] {
		out["AuthorizationStatus"] = "NotAuthorized"
	}
	if desc == "" {
		desc = st.Codes[code]
	}
	if len(desc) > 200 {
		desc = desc[:200]
	}
	sc := map[string]any{"Code": code, "Description": desc}
	if info != "" {
		if len(info) > 1000 {
			info = info[:1000]
		}
		sc["AdditionalInfo"] = info
	}
	out["StatusCode"] = sc
	return out
}

func (st *State) responseProps(op OicpOp) map[string]bool {
	out := map[string]bool{}
	node, _ := schema.Resolve(st.EmpDoc, op.ResponseSchema).(map[string]any)
	if oneOf, ok := node["oneOf"].([]any); ok && len(oneOf) > 0 {
		chosen := oneOf[0]
		for _, b := range oneOf {
			bm, _ := schema.Resolve(st.EmpDoc, b).(map[string]any)
			if p, ok := bm["properties"].(map[string]any); ok && p["StatusCode"] != nil {
				chosen = b
				break
			}
		}
		node, _ = schema.Resolve(st.EmpDoc, chosen).(map[string]any)
	}
	if props, ok := node["properties"].(map[string]any); ok {
		for k := range props {
			out[k] = true
		}
	}
	return out
}

func (st *State) overLimit(op OicpOp) int {
	aupName := aupNames[op.Key]
	if !st.Opts.EnforceAUP || st.Limits[aupName] == 0 {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.Opts.Clock()
	min := now.Unix() / 60
	win := st.Windows[aupName]
	if win[0] != min {
		win[0] = min
		win[1] = 0
	}
	win[1]++
	st.Windows[aupName] = win
	if int(win[1]) > st.Limits[aupName] {
		return int(60-(now.Unix()%60)) + 1
	}
	return 0
}

func (st *State) opcpHandler(op OpcpOp) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body any
		if len(raw) > 0 {
			if strings.Contains(r.Header.Get("Content-Type"), "json") {
				if err := json.Unmarshal(raw, &body); err != nil {
					body = string(raw)
				}
			} else {
				body = string(raw)
			}
		}
		pathParams := ExtractPathParams(op.Path, r)
		rule := st.Mock.Rules.Take(map[string]bool{op.OperationID: true, op.Service + ":" + op.OperationID: true}, body, pathParams)
		idx := st.Mock.Record(r, op.OperationID, pathParams, body, rule)
		if rule != nil && rule.Do["http_status"] != nil && rule.Do["body"] == nil && op.Service != "est" {
			rule.Do["body"] = map[string]any{"errorMessages": []string{fmt.Sprintf("injected %v", rule.Do["http_status"])}, "traceId": newUUID()}
		}
		if ok, code, hdrs, early := mockcore.PreResponse(rule); ok {
			resp := mockcore.WriteJSON(w, code, hdrs, early)
			st.Mock.Finish(idx, code, resp)
			return
		}
		if rule != nil && rule.Do["status_code"] != nil {
			resp := mockcore.WriteJSON(w, http.StatusUnprocessableEntity, nil, map[string]any{"errorMessages": []string{"status_code is OICP only"}, "traceId": newUUID()})
			st.Mock.Finish(idx, http.StatusUnprocessableEntity, resp)
			return
		}
		if st.Opts.RequireAuth && !strings.HasPrefix(strings.ToLower(r.Header.Get("Authorization")), "bearer ") {
			resp := mockcore.WriteJSON(w, http.StatusUnauthorized, nil, map[string]any{"errorMessages": []string{"missing bearer token"}, "traceId": newUUID()})
			st.Mock.Finish(idx, http.StatusUnauthorized, resp)
			return
		}
		if op.Service == "webhooks" {
			code, out := st.handleWebhookAPI(op, r, body)
			resp := mockcore.WriteJSON(w, code, nil, out)
			st.Mock.Finish(idx, code, resp)
			return
		}
		code, media, out := st.opcpDefault(op)
		if media == "application/json" || out == nil {
			resp := mockcore.WriteJSON(w, code, nil, out)
			st.Mock.Finish(idx, code, resp)
			return
		}
		w.Header().Set("Content-Type", media)
		w.WriteHeader(code)
		b := []byte(out.(string))
		_, _ = w.Write(b)
		st.Mock.Finish(idx, code, b)
	}
}

func (st *State) opcpDefault(op OpcpOp) (int, string, any) {
	codeNum := 200
	var chosenKey string
	for k := range op.Responses {
		if strings.HasPrefix(k, "2") {
			var n int
			_, _ = fmt.Sscanf(k, "%d", &n)
			if chosenKey == "" || n < codeNum {
				codeNum = n
				chosenKey = k
			}
		}
	}
	if chosenKey == "" {
		return 200, "application/json", map[string]any{}
	}
	rObj, _ := op.Responses[chosenKey].(map[string]any)
	content, _ := rObj["content"].(map[string]any)
	if appJSON, ok := content["application/json"].(map[string]any); ok {
		return codeNum, "application/json", schema.Sample(st.OpcpDocs[op.DocName], appJSON["schema"], 0, "")
	}
	for media := range content {
		return codeNum, media, base64.StdEncoding.EncodeToString([]byte("mock-" + op.OperationID))
	}
	return codeNum, "application/json", nil
}

func (st *State) handleWebhookAPI(op OpcpOp, r *http.Request, body any) (int, any) {
	bm, _ := body.(map[string]any)
	id := r.PathValue("id")
	st.mu.Lock()
	defer st.mu.Unlock()
	switch op.OperationID {
	case "create-webhook-endpoint":
		u, _ := bm["url"].(string)
		evts := toStrSlice(bm["enabledEvents"])
		if u == "" || len(evts) == 0 {
			return 400, map[string]any{"errorMessages": []string{"url and enabledEvents are required"}, "traceId": newUUID()}
		}
		for _, e := range evts {
			if !st.EnabledEvts[e] {
				return 400, map[string]any{"errorMessages": []string{"unknown event type: " + e}, "traceId": newUUID()}
			}
		}
		ep := map[string]any{
			"id":            newUUID(),
			"apiVersion":    strOr(bm["apiVersion"], "1.0.0"),
			"created":       st.Opts.Clock().Unix(),
			"description":   strOr(bm["description"], ""),
			"enabledEvents": evts,
			"metadata":      bm["metadata"],
			"status":        strOr(bm["status"], "enabled"),
			"url":           u,
			"secret":        randomHex(16),
			"providerIds":   bm["providerIds"],
		}
		st.Endpoints[ep["id"].(string)] = ep
		return 201, ep
	case "get-webhook-endpoints":
		list := make([]map[string]any, 0, len(st.Endpoints))
		for _, ep := range st.Endpoints {
			list = append(list, redactSecret(ep))
		}
		return 200, list
	case "get-webhook-endpoint":
		ep := st.Endpoints[id]
		if ep == nil {
			return 404, map[string]any{"errorMessages": []string{"no such endpoint"}, "traceId": newUUID()}
		}
		return 200, redactSecret(ep)
	case "update-webhook-endpoint":
		ep := st.Endpoints[id]
		if ep == nil {
			return 404, map[string]any{"errorMessages": []string{"no such endpoint"}, "traceId": newUUID()}
		}
		for _, k := range []string{"apiVersion", "description", "enabledEvents", "metadata", "status", "url", "providerIds"} {
			if v, ok := bm[k]; ok {
				ep[k] = v
			}
		}
		return 200, redactSecret(ep)
	default:
		if st.Endpoints[id] != nil {
			delete(st.Endpoints, id)
			return 200, map[string]any{}
		}
		return 404, map[string]any{"errorMessages": []string{"no such endpoint"}, "traceId": newUUID()}
	}
}

func (st *State) driveOicp(op *OicpOp, spec map[string]any) (map[string]any, int, error) {
	target := strings.TrimRight(spec["target"].(string), "/")
	sent := spec["body"]
	if sent == nil {
		sent = schema.Sample(st.EmpDoc, op.RequestSchema, 0, "")
	}
	reqProbs := schema.Validate(st.EmpDoc, op.RequestSchema, sent, nil)
	pp := map[string]string{"operatorID": "TR*ZES", "providerID": "TRTST", "externalID": "TRTST"}
	if rawPP, ok := spec["path_params"].(map[string]any); ok {
		for k, v := range rawPP {
			pp[k] = fmt.Sprint(v)
		}
	}
	path := op.Path
	for k, v := range pp {
		path = strings.ReplaceAll(path, "{"+k+"}", url.PathEscape(v))
	}
	rawBody, _ := json.Marshal(sent)
	req, _ := http.NewRequest(http.MethodPost, target+path, bytes.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	if rawH, ok := spec["headers"].(map[string]any); ok {
		for k, v := range rawH {
			req.Header.Set(k, fmt.Sprint(v))
		}
	}
	resp, err := st.Opts.HTTPClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	var answer any
	_ = json.NewDecoder(resp.Body).Decode(&answer)
	var respProbs []string
	if answer == nil {
		respProbs = []string{"response is not JSON"}
	} else {
		respProbs = schema.Validate(st.EmpDoc, op.ResponseSchema, answer, nil)
	}
	return map[string]any{
		"operation":         op.Key,
		"url":               req.URL.String(),
		"sent":              sent,
		"request_valid":     len(reqProbs) == 0,
		"request_problems":  reqProbs,
		"status":            resp.StatusCode,
		"response":          answer,
		"response_valid":    resp.StatusCode == 200 && len(respProbs) == 0,
		"response_problems": respProbs,
	}, resp.StatusCode, nil
}

func (st *State) oicpByKey(key string) *OicpOp {
	for i := range st.OicpOps {
		if st.OicpOps[i].Key == key || st.OicpOps[i].OperationID == key {
			return &st.OicpOps[i]
		}
	}
	return nil
}

func loadOicpOps(doc map[string]any) ([]OicpOp, error) {
	paths, _ := doc["paths"].(map[string]any)
	var ops []OicpOp
	for path, rawItem := range paths {
		item, _ := rawItem.(map[string]any)
		post, _ := item["post"].(map[string]any)
		oid, _ := post["operationId"].(string)
		key, ok := oicpKeys[strings.ToLower(oid)]
		if !ok {
			return nil, fmt.Errorf("operation %s not mapped in oicpKeys", oid)
		}
		dir, _ := post["x-emp-direction"].(string)
		if dir == "" {
			if desc, _ := post["description"].(string); strings.Contains(desc, "To `SEND`") {
				dir = "SEND"
			} else {
				dir = "RECEIVE"
			}
		}
		role := "driven"
		if dir == "SEND" {
			role = "served"
		}
		rb, _ := post["requestBody"].(map[string]any)
		rc, _ := rb["content"].(map[string]any)
		rj, _ := rc["application/json"].(map[string]any)
		resps, _ := post["responses"].(map[string]any)
		r200, _ := resps["200"].(map[string]any)
		r200c, _ := r200["content"].(map[string]any)
		r200j, _ := r200c["application/json"].(map[string]any)
		ops = append(ops, OicpOp{Key: key, OperationID: oid, Path: path, Role: role, RequestSchema: rj["schema"], ResponseSchema: r200j["schema"]})
	}
	return ops, nil
}

func parseStatusCodes(empDoc map[string]any) (map[string]string, error) {
	paths, _ := empDoc["paths"].(map[string]any)
	for _, rawItem := range paths {
		item, _ := rawItem.(map[string]any)
		post, _ := item["post"].(map[string]any)
		resps, _ := post["responses"].(map[string]any)
		r200, _ := resps["200"].(map[string]any)
		r200c, _ := r200["content"].(map[string]any)
		r200j, _ := r200c["application/json"].(map[string]any)
		sc, _ := r200j["schema"].(map[string]any)
		props, _ := sc["properties"].(map[string]any)
		status, _ := props["StatusCode"].(map[string]any)
		if status == nil {
			continue
		}
		sProps, _ := status["properties"].(map[string]any)
		codeObj, _ := sProps["Code"].(map[string]any)
		if table, ok := codeObj["description"].(string); ok {
			codes := map[string]string{}
			for _, m := range reStatusRow.FindAllStringSubmatch(table, -1) {
				codes[m[1]] = strings.TrimSpace(strings.TrimRight(m[2], "."))
			}
			if len(codes) > 0 {
				return codes, nil
			}
		}
	}
	return nil, fmt.Errorf("no StatusCode table found in %s", EmpFile)
}

func extractRegistrableEvents(doc map[string]any) map[string]bool {
	out := map[string]bool{}
	paths, _ := doc["paths"].(map[string]any)
	ep, _ := paths["/v1/webhook/endpoints"].(map[string]any)
	post, _ := ep["post"].(map[string]any)
	rb, _ := post["requestBody"].(map[string]any)
	rc, _ := rb["content"].(map[string]any)
	rj, _ := rc["application/json"].(map[string]any)
	inlined, _ := schema.Inline(doc, rj["schema"], nil).(map[string]any)
	props, _ := inlined["properties"].(map[string]any)
	ee, _ := props["enabledEvents"].(map[string]any)
	items, _ := ee["items"].(map[string]any)
	for _, v := range toStrSlice(items["enum"]) {
		out[v] = true
	}
	return out
}

func normalizeRouteParams(p string) string {
	var b strings.Builder
	inBrace := false
	for i := 0; i < len(p); i++ {
		ch := p[i]
		if ch == '{' {
			inBrace = true
		} else if ch == '}' {
			inBrace = false
		}
		if inBrace && ch == '-' {
			b.WriteByte('_')
		} else {
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func redactSecret(ep map[string]any) map[string]any {
	c := map[string]any{}
	for k, v := range ep {
		if k != "secret" {
			c[k] = v
		}
	}
	return c
}

func isoMs(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func strOr(v any, fallback string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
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

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	}
	return 0, false
}
