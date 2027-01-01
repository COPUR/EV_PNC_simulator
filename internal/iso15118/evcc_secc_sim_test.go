package iso15118

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPLT45GherkinAndEndToEndEVCCSECCWithTestPKIAndOCPICDR(t *testing.T) {
	featurePath := filepath.Join("..", "..", "features", "plt", "78_iso15118_evcc_secc_simulation.feature")
	rawFeature, err := os.ReadFile(featurePath)
	if err != nil {
		t.Fatalf("expected Gherkin feature at %s: %v", featurePath, err)
	}
	featureText := string(rawFeature)
	for _, token := range []string{
		"@PLT-45",
		"@P2-10",
		"@UC-PLT-56",
		"@PLT-FS-06",
		"@PLT-F78",
		"/plt/iso15118-simulation/evpnc-platform-infra/mvp-1/evcc-secc-session-sim/v01/run-iso15118-sim",
	} {
		if !strings.Contains(featureText, token) {
			t.Errorf("Gherkin feature missing required traceability token %q", token)
		}
	}

	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	pki, err := NewTestPKI(now)
	if err != nil {
		t.Fatalf("NewTestPKI failed: %v", err)
	}

	evccBundle, err := pki.IssueEVCCContract("TR-TST-C00000045-1", now.Add(-24*time.Hour), now.Add(365*24*time.Hour))
	if err != nil {
		t.Fatalf("IssueEVCCContract failed: %v", err)
	}

	// Capture OCPI Session PUT and CDR POST with idempotent deduplication.
	var mu sync.Mutex
	sessions := map[string]map[string]any{}
	cdrs := map[string]map[string]any{}
	ocpiRx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/ocpi/2.2.1/sessions/"):
			if id, _ := body["id"].(string); id != "" {
				sessions[id] = body
			}
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/ocpi/2.2.1/cdrs":
			if id, _ := body["id"].(string); id != "" {
				cdrs[id] = body
			}
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status_code": 1000})
	}))
	defer ocpiRx.Close()

	req := SimulationRequest{
		SessionID:       "SES-PLT45-0001",
		EvseUID:         "TR*ZES*E45001",
		LocationID:      "LOC-IST-045",
		CountryCode:     "TR",
		PartyID:         "ZES",
		ISO15118Version: "ISO_15118_20",
		EnergyKwh:       24.5,
		PricePerKwh:     8.50,
		Duration:        32 * time.Minute,
		Now:             now,
		OCPIBaseURL:     ocpiRx.URL,
		OCPIClient:      ocpiRx.Client(),
	}

	res, err := RunEVCCSECCSession(pki, evccBundle, req)
	if err != nil {
		t.Fatalf("RunEVCCSECCSession failed: %v", err)
	}
	if !res.TLSVerified || res.EMAID != "TR-TST-C00000045-1" || res.ISO15118Version != "ISO_15118_20" {
		t.Fatalf("unexpected simulation metadata: %+v", res)
	}
	if len(res.Stages) < 6 {
		t.Fatalf("expected full EVCC-SECC stage sequence (>=6), got %v", res.Stages)
	}
	if res.OCSession == nil || res.OCSession.Status != "COMPLETED" || res.OCSession.Kwh != 24.5 {
		t.Fatalf("expected COMPLETED OCPI session, got %+v", res.OCSession)
	}
	if res.OCCDR == nil || res.OCCDR.SessionID != "SES-PLT45-0001" || res.OCCDR.TotalEnergy != 24.5 || res.OCCDR.TotalCost <= 0 {
		t.Fatalf("expected valid OCPI CDR, got %+v", res.OCCDR)
	}

	// Idempotency: re-running with the same deterministic SessionID does not duplicate OCPI CDRs.
	res2, err := RunEVCCSECCSession(pki, evccBundle, req)
	if err != nil {
		t.Fatalf("second RunEVCCSECCSession failed: %v", err)
	}
	if res2.OCCDR.ID != res.OCCDR.ID || res2.OCSession.ID != res.OCSession.ID {
		t.Fatalf("expected deterministic OCPI IDs across re-runs: %s vs %s", res.OCCDR.ID, res2.OCCDR.ID)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sessions) != 1 || len(cdrs) != 1 {
		t.Fatalf("expected exactly 1 OCPI session and 1 OCPI CDR after idempotent re-run, got %d sessions and %d cdrs", len(sessions), len(cdrs))
	}
}

func TestPLT45EVCCSECCFailClosedPKIAndValidation(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	pki, err := NewTestPKI(now)
	if err != nil {
		t.Fatalf("NewTestPKI failed: %v", err)
	}

	validReq := SimulationRequest{
		SessionID:   "SES-PLT45-NEG",
		EvseUID:     "TR*ZES*E45001",
		LocationID:  "LOC-IST-045",
		CountryCode: "TR",
		PartyID:     "ZES",
		EnergyKwh:   10.0,
		PricePerKwh: 7.0,
		Duration:    15 * time.Minute,
		Now:         now,
	}

	t.Run("rogue untrusted CA certificate rejected by mTLS", func(t *testing.T) {
		roguePKI, err := NewTestPKI(now)
		if err != nil {
			t.Fatal(err)
		}
		rogueEVCC, err := roguePKI.IssueEVCCContract("TR-ROG-C00000099-9", now.Add(-time.Hour), now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		res, err := RunEVCCSECCSession(pki, rogueEVCC, validReq)
		if err == nil || res.OCSession != nil || res.OCCDR != nil {
			t.Fatalf("expected rogue CA EVCC to fail closed with zero OCPI output, got res=%+v err=%v", res, err)
		}
	})

	t.Run("expired contract certificate fails closed", func(t *testing.T) {
		expiredEVCC, err := pki.IssueEVCCContract("TR-TST-C00000046-2", now.Add(-48*time.Hour), now.Add(-1*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		res, err := RunEVCCSECCSession(pki, expiredEVCC, validReq)
		if err == nil || res.OCSession != nil || res.OCCDR != nil {
			t.Fatalf("expected expired cert to fail closed with zero OCPI output, got res=%+v err=%v", res, err)
		}
	})

	t.Run("CRL-revoked contract certificate fails closed", func(t *testing.T) {
		revokedEVCC, err := pki.IssueEVCCContract("TR-TST-C00000047-3", now.Add(-time.Hour), now.Add(24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		pki.RevokeSerial(revokedEVCC.SerialHex)
		res, err := RunEVCCSECCSession(pki, revokedEVCC, validReq)
		if err == nil || res.OCSession != nil || res.OCCDR != nil {
			t.Fatalf("expected revoked cert to fail closed with zero OCPI output, got res=%+v err=%v", res, err)
		}
	})

	t.Run("invalid energy or nil inputs fail closed", func(t *testing.T) {
		goodEVCC, err := pki.IssueEVCCContract("TR-TST-C00000048-4", now.Add(-time.Hour), now.Add(24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		badReq := validReq
		badReq.EnergyKwh = 0
		if _, err := RunEVCCSECCSession(pki, goodEVCC, badReq); err == nil {
			t.Fatal("expected non-positive EnergyKwh to fail closed")
		}
		if _, err := RunEVCCSECCSession(nil, goodEVCC, validReq); err == nil {
			t.Fatal("expected nil PKI to fail closed")
		}
		if _, err := RunEVCCSECCSession(pki, nil, validReq); err == nil {
			t.Fatal("expected nil EVCC bundle to fail closed")
		}
		if _, err := pki.IssueEVCCContract("", now.Add(-time.Hour), now.Add(time.Hour)); err == nil {
			t.Fatal("expected empty EMAID to fail closed")
		}
	})

	t.Run("OCPI receiver error fails closed and default request fields succeed", func(t *testing.T) {
		goodEVCC, err := pki.IssueEVCCContract("TR-TST-C00000049-5", now.Add(-time.Hour), now.Add(24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		errRx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer errRx.Close()

		failReq := validReq
		failReq.OCPIBaseURL = errRx.URL
		failReq.OCPIClient = errRx.Client()
		if _, err := RunEVCCSECCSession(pki, goodEVCC, failReq); err == nil {
			t.Fatal("expected OCPI 500 response to fail closed")
		}

		// Default SessionID, ISO15118Version, Duration, and Now=zero on local run.
		minPKI, err := NewTestPKI(time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		liveEVCC, err := minPKI.IssueEVCCContract("TR-TST-C00000050-6", time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		res, err := RunEVCCSECCSession(minPKI, liveEVCC, SimulationRequest{
			EvseUID:     "TR*ZES*E45001",
			LocationID:  "LOC-IST-045",
			CountryCode: "TR",
			PartyID:     "ZES",
			EnergyKwh:   5.0,
			PricePerKwh: 8.0,
		})
		if err != nil || res.ISO15118Version != "ISO_15118_2" || res.SessionID == "" {
			t.Fatalf("expected default-field simulation to succeed, got res=%+v err=%v", res, err)
		}
	})

	t.Run("handshake fallback branches covered", func(t *testing.T) {
		pool := DefaultPool("GIREVE_CCP")
		pools := map[string]*CertificatePool{"GIREVE_CCP": pool}

		noPnc := DefaultSeccConfig("TR*ZES*E45001")
		noPnc.PncEnabled = false
		if r := RunPncHandshake(noPnc, sampleCert(now, "S1", "GIREVE_CCP", false), pools, time.Time{}, "guest_start"); r.FailureClass != "evse_software" || r.FallbackOptions[0] != "guest_start" {
			t.Fatalf("expected PnC-disabled guest_start fallback, got %+v", r)
		}

		v20Cert := sampleCert(now, "S2", "GIREVE_CCP", false)
		v20Cert.ISO15118Version = "ISO_15118_20"
		if r := RunPncHandshake(DefaultSeccConfig("TR*ZES*E45001"), v20Cert, pools, now, ""); r.FailureClass != "evse_software" {
			t.Fatalf("expected version mismatch evse_software, got %+v", r)
		}

		untrusted := sampleCert(now, "S3", "GIREVE_CCP", false)
		untrusted.ChainTrusted = false
		if r := RunPncHandshake(DefaultSeccConfig("TR*ZES*E45001"), untrusted, pools, now, "app_start"); r.FailureClass != "certificate_expired_or_revoked" {
			t.Fatalf("expected untrusted chain failure, got %+v", r)
		}

		rejectedSecc := DefaultSeccConfig("TR*ZES*E45001")
		rejectedSecc.RejectedEMAIDs = map[string]bool{"TR-TST-C00001-9": true}
		if r := RunPncHandshake(rejectedSecc, sampleCert(now, "S4", "GIREVE_CCP", false), pools, now, "app_start"); r.FailureClass != "authorization_rejected" {
			t.Fatalf("expected authorization_rejected, got %+v", r)
		}
	})
}
