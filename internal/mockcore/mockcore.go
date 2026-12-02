// Package mockcore provides shared request logging, rule pre-responses, and /_mock admin handlers.
package mockcore

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/COPUR/EV_PNC_simulator/internal/inject"
)

const logLimit = 1000

var maskedHeaders = map[string]bool{
	"authorization":        true,
	"x-hubject-signature":  true,
	"payload-signature":    true,
	"x-operator-signature": true,
}

var skipHeaders = map[string]bool{
	"host": true, "user-agent": true, "accept-encoding": true, "connection": true,
}

// LogEntry records one handled mock HTTP exchange.
type LogEntry struct {
	N          int               `json:"n"`
	Operation  string            `json:"operation"`
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	PathParams map[string]string `json:"path_params"`
	Query      map[string]string `json:"query"`
	Headers    map[string]string `json:"headers"`
	Body       any               `json:"body"`
	Rule       *string           `json:"rule"`
	Status     int               `json:"status"`
	Response   any               `json:"response"`
}

// Mock holds rule state and ring-buffered request logs.
type Mock struct {
	Name  string
	Rules inject.RuleSet
	mu    sync.Mutex
	seq   int
	log   []LogEntry
}

// New constructs a Mock instance.
func New(name string) *Mock {
	return &Mock{Name: name}
}

// Record stores an incoming HTTP request before execution.
func (m *Mock) Record(r *http.Request, op string, pathParams map[string]string, body any, rule *inject.Rule) int {
	hdrs := map[string]string{}
	for k, vals := range r.Header {
		lk := strings.ToLower(k)
		if skipHeaders[lk] {
			continue
		}
		if maskedHeaders[lk] {
			hdrs[lk] = "***"
		} else if len(vals) > 0 {
			hdrs[lk] = vals[0]
		}
	}
	q := map[string]string{}
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 {
			q[k] = vals[0]
		}
	}
	var ruleID *string
	if rule != nil {
		id := rule.ID
		ruleID = &id
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	entry := LogEntry{
		N:          m.seq,
		Operation:  op,
		Method:     r.Method,
		Path:       r.URL.Path,
		PathParams: pathParams,
		Query:      q,
		Headers:    hdrs,
		Body:       body,
		Rule:       ruleID,
	}
	m.log = append(m.log, entry)
	if len(m.log) > logLimit {
		m.log = m.log[len(m.log)-logLimit:]
	}
	return len(m.log) - 1
}

// Finish updates the status and parsed response payload in the log entry.
func (m *Mock) Finish(idx int, status int, rawBody []byte) {
	var parsed any
	if len(rawBody) > 0 {
		_ = json.Unmarshal(rawBody, &parsed)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if idx >= 0 && idx < len(m.log) {
		m.log[idx].Status = status
		m.log[idx].Response = parsed
	}
}

// PreResponse handles shared delay_ms, rate_limit (429), and http_status rules.
// Returns (handled=true, status, headers, jsonBody).
func PreResponse(rule *inject.Rule) (bool, int, map[string]string, any) {
	if rule == nil {
		return false, 0, nil, nil
	}
	if ms, ok := toInt(rule.Do["delay_ms"]); ok && ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	if rl, ok := rule.Do["rate_limit"].(map[string]any); ok {
		retry := 1
		if rs, ok := toInt(rl["retry_after_s"]); ok {
			retry = rs
		}
		return true, http.StatusTooManyRequests, map[string]string{"Retry-After": itoa(retry)}, map[string]any{"message": "Too Many Requests"}
	}
	if code, ok := toInt(rule.Do["http_status"]); ok {
		hdrs := map[string]string{}
		if rawH, ok := rule.Do["headers"].(map[string]any); ok {
			for k, v := range rawH {
				if s, ok := v.(string); ok {
					hdrs[k] = s
				}
			}
		}
		body := rule.Do["body"]
		if body == nil {
			body = map[string]any{}
		}
		return true, code, hdrs, body
	}
	return false, 0, nil, nil
}

// MountAdmin registers /_mock admin routes on a ServeMux.
func MountAdmin(
	mux *http.ServeMux,
	m *Mock,
	knownOps func() map[string]bool,
	describe func() map[string]any,
	reset func(),
) {
	mux.HandleFunc("GET /_mock/health", func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{"status": "ok", "mock": m.Name}
		for k, v := range describe() {
			out[k] = v
		}
		WriteJSON(w, http.StatusOK, nil, out)
	})
	mux.HandleFunc("POST /_mock/rules", func(w http.ResponseWriter, r *http.Request) {
		var spec map[string]any
		if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
			WriteJSON(w, http.StatusUnprocessableEntity, nil, map[string]any{"error": err.Error()})
			return
		}
		rule, err := m.Rules.Add(spec, knownOps())
		if err != nil {
			WriteJSON(w, http.StatusUnprocessableEntity, nil, map[string]any{"error": err.Error()})
			return
		}
		WriteJSON(w, http.StatusCreated, nil, rule)
	})
	mux.HandleFunc("GET /_mock/rules", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, nil, m.Rules.List())
	})
	mux.HandleFunc("DELETE /_mock/rules", func(w http.ResponseWriter, r *http.Request) {
		m.Rules.Clear()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /_mock/rules/{rule_id}", func(w http.ResponseWriter, r *http.Request) {
		if m.Rules.Remove(r.PathValue("rule_id")) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		WriteJSON(w, http.StatusNotFound, nil, map[string]any{"error": "no such rule"})
	})
	mux.HandleFunc("GET /_mock/requests", func(w http.ResponseWriter, r *http.Request) {
		opFilter := r.URL.Query().Get("operation")
		m.mu.Lock()
		var rows []LogEntry
		for _, e := range m.log {
			if opFilter == "" || e.Operation == opFilter {
				rows = append(rows, e)
			}
		}
		m.mu.Unlock()
		if rows == nil {
			rows = []LogEntry{}
		}
		WriteJSON(w, http.StatusOK, nil, rows)
	})
	mux.HandleFunc("DELETE /_mock/requests", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.log = nil
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /_mock/reset", func(w http.ResponseWriter, r *http.Request) {
		m.Rules.Clear()
		m.mu.Lock()
		m.log = nil
		m.mu.Unlock()
		if reset != nil {
			reset()
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// WriteJSON encodes payload with optional extra response headers and returns serialized bytes.
func WriteJSON(w http.ResponseWriter, status int, headers map[string]string, payload any) []byte {
	for k, v := range headers {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json")
	b, _ := json.Marshal(payload)
	w.WriteHeader(status)
	_, _ = w.Write(b)
	return b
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

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
