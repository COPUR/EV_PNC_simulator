// Package echx implements an ECHX OCPI 2.2.1 mock hub simulator with
// paginated Link-header responses, "-" placeholder fields (T-EC-09),
// and deterministic failure injection (T-EC-15).
package echx

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// FaultMode selects an injected failure mode for T-EC-15 testing.
type FaultMode string

const (
	FaultNone        FaultMode = ""
	Fault5xx         FaultMode = "5xx"
	FaultTimeout     FaultMode = "timeout"
	FaultPartialPage FaultMode = "partial_page"
	FaultEmptyLink   FaultMode = "empty_link"
)

// Fault configures a failure injection rule on the ECHX simulator.
type Fault struct {
	Mode       FaultMode
	StatusCode int
	Delay      time.Duration
}

// Location is a minimal OCPI location record carrying ECHX "-" placeholder fields.
type Location struct {
	ID           string `json:"id"`
	CountryCode  string `json:"country_code"`
	PartyID      string `json:"party_id"`
	Name         string `json:"name"`
	OperatorName string `json:"operator_name"`
}

// Simulator serves ECHX OCPI endpoints with thread-safe fault injection.
type Simulator struct {
	mu        sync.RWMutex
	locations []Location
	fault     Fault
}

// NewSimulator creates an ECHX simulator pre-seeded with n locations.
func NewSimulator(n int) *Simulator {
	locs := make([]Location, 0, n)
	for i := 1; i <= n; i++ {
		locs = append(locs, Location{
			ID:           fmt.Sprintf("ECHX-LOC-%03d", i),
			CountryCode:  "TR",
			PartyID:      "ECX",
			Name:         fmt.Sprintf("Corridor Station %d", i),
			OperatorName: "-",
		})
	}
	return &Simulator{locations: locs}
}

// SetFault configures the active failure injection mode.
func (s *Simulator) SetFault(f Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fault = f
}

// ClearFault resets failure injection back to normal operation.
func (s *Simulator) ClearFault() {
	s.SetFault(Fault{Mode: FaultNone})
}

// Handler returns the HTTP handler for the ECHX mock hub.
func (s *Simulator) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ocpi/2.2.1/locations", s.handleLocations)
	return mux
}

func (s *Simulator) handleLocations(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	fault := s.fault
	total := len(s.locations)
	locs := s.locations
	s.mu.RUnlock()

	switch fault.Mode {
	case Fault5xx:
		code := fault.StatusCode
		if code < 500 || code > 599 {
			code = http.StatusInternalServerError
		}
		http.Error(w, "injected 5xx failure", code)
		return
	case FaultTimeout:
		delay := fault.Delay
		if delay <= 0 {
			delay = 5 * time.Second
		}
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}

	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 25
	}

	end := offset + limit
	if end > total {
		end = total
	}
	var page []Location
	if offset < total {
		page = append([]Location(nil), locs[offset:end]...)
	} else {
		page = []Location{}
	}

	if fault.Mode == FaultPartialPage && len(page) > 1 {
		page = page[:len(page)/2]
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	w.Header().Set("X-Limit", strconv.Itoa(limit))

	if fault.Mode == FaultEmptyLink {
		w.Header()["Link"] = []string{""}
	} else if end < total {
		nextURL := fmt.Sprintf("<%s?offset=%d&limit=%d>; rel=\"next\"", r.URL.Path, end, limit)
		w.Header().Set("Link", nextURL)
	}

	_ = json.NewEncoder(w).Encode(map[string]any{
		"data":           page,
		"status_code":    1000,
		"status_message": "Success",
		"timestamp":      time.Now().UTC().Format(time.RFC3339),
	})
}
