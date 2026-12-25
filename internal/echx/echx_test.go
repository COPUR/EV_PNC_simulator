package echx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/COPUR/EV_PNC_simulator/internal/echx"
)

type ocpiEnvelope struct {
	Data       []map[string]any `json:"data"`
	StatusCode int              `json:"status_code"`
}

func TestECHXPaginationLinkHeadersAndDashFields_TEC09(t *testing.T) {
	sim := echx.NewSimulator(5)
	srv := httptest.NewServer(sim.Handler())
	defer srv.Close()

	// Page 1: offset=0, limit=2
	resp1, err := http.Get(srv.URL + "/ocpi/2.2.1/locations?offset=0&limit=2")
	if err != nil {
		t.Fatalf("GET page 1: %v", err)
	}
	defer resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("page 1 status=%d, want 200", resp1.StatusCode)
	}
	if got := resp1.Header.Get("X-Total-Count"); got != "5" {
		t.Fatalf("X-Total-Count=%q, want 5", got)
	}
	link1 := resp1.Header.Get("Link")
	if !strings.Contains(link1, "offset=2") || !strings.Contains(link1, `rel="next"`) {
		t.Fatalf("unexpected Link header on page 1: %q", link1)
	}
	var env1 ocpiEnvelope
	if err := json.NewDecoder(resp1.Body).Decode(&env1); err != nil {
		t.Fatalf("decode page 1: %v", err)
	}
	if len(env1.Data) != 2 {
		t.Fatalf("page 1 len=%d, want 2", len(env1.Data))
	}
	// Verify "-" placeholder field per T-EC-09
	if env1.Data[0]["operator_name"] != "-" {
		t.Fatalf("expected '-' placeholder field, got %v", env1.Data[0]["operator_name"])
	}

	// Final page: offset=4, limit=2 -> 1 item, no Link header
	resp3, err := http.Get(srv.URL + "/ocpi/2.2.1/locations?offset=4&limit=2")
	if err != nil {
		t.Fatalf("GET page 3: %v", err)
	}
	defer resp3.Body.Close()
	if link3 := resp3.Header.Get("Link"); link3 != "" {
		t.Fatalf("expected empty Link header on final page, got %q", link3)
	}
	var env3 ocpiEnvelope
	if err := json.NewDecoder(resp3.Body).Decode(&env3); err != nil {
		t.Fatalf("decode page 3: %v", err)
	}
	if len(env3.Data) != 1 {
		t.Fatalf("page 3 len=%d, want 1", len(env3.Data))
	}
}

func TestECHXFailureInjection_TEC15(t *testing.T) {
	sim := echx.NewSimulator(5)
	srv := httptest.NewServer(sim.Handler())
	defer srv.Close()

	// 1. 5xx injection
	sim.SetFault(echx.Fault{Mode: echx.Fault5xx, StatusCode: http.StatusServiceUnavailable})
	resp5xx, err := http.Get(srv.URL + "/ocpi/2.2.1/locations?offset=0&limit=2")
	if err != nil {
		t.Fatalf("GET 5xx: %v", err)
	}
	resp5xx.Body.Close()
	if resp5xx.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("5xx status=%d, want 503", resp5xx.StatusCode)
	}

	// 2. Timeout injection
	sim.SetFault(echx.Fault{Mode: echx.FaultTimeout, Delay: 300 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/ocpi/2.2.1/locations", nil)
	if _, err := http.DefaultClient.Do(req); err == nil {
		t.Fatal("expected timeout error, got nil")
	}

	// 3. Partial page injection
	sim.SetFault(echx.Fault{Mode: echx.FaultPartialPage})
	respPart, err := http.Get(srv.URL + "/ocpi/2.2.1/locations?offset=0&limit=4")
	if err != nil {
		t.Fatalf("GET partial: %v", err)
	}
	defer respPart.Body.Close()
	var envPart ocpiEnvelope
	if err := json.NewDecoder(respPart.Body).Decode(&envPart); err != nil {
		t.Fatalf("decode partial: %v", err)
	}
	if len(envPart.Data) >= 4 {
		t.Fatalf("expected truncated partial page (<4 items), got %d", len(envPart.Data))
	}

	// 4. Empty Link header injection
	sim.SetFault(echx.Fault{Mode: echx.FaultEmptyLink})
	respEmptyLink, err := http.Get(srv.URL + "/ocpi/2.2.1/locations?offset=0&limit=2")
	if err != nil {
		t.Fatalf("GET empty link: %v", err)
	}
	defer respEmptyLink.Body.Close()
	if _, present := respEmptyLink.Header["Link"]; !present || respEmptyLink.Header.Get("Link") != "" {
		t.Fatalf("expected present empty Link header, got %#v", respEmptyLink.Header["Link"])
	}

	// 5. Clear fault restores normal 200
	sim.ClearFault()
	respOK, err := http.Get(srv.URL + "/ocpi/2.2.1/locations?offset=0&limit=2")
	if err != nil {
		t.Fatalf("GET after clear: %v", err)
	}
	respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("after clear status=%d, want 200", respOK.StatusCode)
	}
}
