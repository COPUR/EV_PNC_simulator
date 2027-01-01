package iso15118

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

// TestPKI holds an ephemeral ECDSA P-256 V2G Root CA, MO Sub-CA, SECC TLS server certificate,
// and an in-memory CRL for ISO 15118-2 / 15118-20 Plug&Charge simulation.
type TestPKI struct {
	mu           sync.RWMutex
	V2GRootCert  *x509.Certificate
	V2GRootKey   *ecdsa.PrivateKey
	V2GRootPool  *x509.CertPool
	MOSubCACert  *x509.Certificate
	MOSubCAKey   *ecdsa.PrivateKey
	SECCCert     tls.Certificate
	RevokedHexes map[string]bool
	nextSerial   int64
}

// EVCCContractBundle holds an EVCC's X.509 contract certificate chain and EMAID.
type EVCCContractBundle struct {
	EMAID     string
	SerialHex string
	Leaf      *x509.Certificate
	TLSCert   tls.Certificate
}

// SimulationRequest parameterizes one end-to-end EVCC <-> SECC Plug&Charge session.
type SimulationRequest struct {
	SessionID       string
	EvseUID         string
	LocationID      string
	CountryCode     string
	PartyID         string
	ISO15118Version string
	EnergyKwh       float64
	PricePerKwh     float64
	Duration        time.Duration
	Now             time.Time
	OCPIBaseURL     string
	OCPIClient      *http.Client
}

// OCPISession represents the OCPI 2.2.1 Session emitted upon Plug&Charge completion.
type OCPISession struct {
	ID            string  `json:"id"`
	CountryCode   string  `json:"country_code"`
	PartyID       string  `json:"party_id"`
	StartDateTime string  `json:"start_date_time"`
	EndDateTime   string  `json:"end_date_time"`
	Kwh           float64 `json:"kwh"`
	AuthMethod    string  `json:"auth_method"`
	EMAID         string  `json:"emaid"`
	LocationID    string  `json:"location_id"`
	EvseUID       string  `json:"evse_uid"`
	Currency      string  `json:"currency"`
	TotalCost     float64 `json:"total_cost"`
	Status        string  `json:"status"`
	LastUpdated   string  `json:"last_updated"`
}

// OCPICDR represents the OCPI 2.2.1 Charge Detail Record emitted at SessionStop.
type OCPICDR struct {
	ID            string  `json:"id"`
	SessionID     string  `json:"session_id"`
	CountryCode   string  `json:"country_code"`
	PartyID       string  `json:"party_id"`
	StartDateTime string  `json:"start_date_time"`
	EndDateTime   string  `json:"end_date_time"`
	AuthMethod    string  `json:"auth_method"`
	EMAID         string  `json:"emaid"`
	LocationID    string  `json:"location_id"`
	EvseUID       string  `json:"evse_uid"`
	Currency      string  `json:"currency"`
	TotalCost     float64 `json:"total_cost"`
	TotalEnergy   float64 `json:"total_energy"`
	TotalTime     float64 `json:"total_time"`
	LastUpdated   string  `json:"last_updated"`
}

// SimulationResult reports cryptographic mTLS verification, ISO 15118 stages, and OCPI outputs.
type SimulationResult struct {
	SessionID       string
	EMAID           string
	ISO15118Version string
	TLSVerified     bool
	Stages          []string
	OCSession       *OCPISession
	OCCDR           *OCPICDR
}

// NewTestPKI generates an ephemeral in-memory V2G Root CA, MO Sub-CA, and SECC TLS server certificate.
func NewTestPKI(now time.Time) (*TestPKI, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate V2G root key: %w", err)
	}
	rootTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "EV-PNC-V2G-TEST-ROOT-CA", Organization: []string{"EV_PNC Test PKI"}},
		NotBefore:             now.Add(-24 * time.Hour),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            2,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTmpl, rootTmpl, &rootKey.PublicKey, rootKey)
	if err != nil {
		return nil, fmt.Errorf("create V2G root cert: %w", err)
	}
	rootCert, err := x509.ParseCertificate(rootDER)
	if err != nil {
		return nil, err
	}

	moKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate MO sub-CA key: %w", err)
	}
	moTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(2),
		Subject:               pkix.Name{CommonName: "EV-PNC-MO-SUB-CA-1", Organization: []string{"EV_PNC Test PKI"}},
		NotBefore:             now.Add(-24 * time.Hour),
		NotAfter:              now.Add(5 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
	}
	moDER, err := x509.CreateCertificate(rand.Reader, moTmpl, rootCert, &moKey.PublicKey, rootKey)
	if err != nil {
		return nil, fmt.Errorf("create MO sub-CA cert: %w", err)
	}
	moCert, err := x509.ParseCertificate(moDER)
	if err != nil {
		return nil, err
	}

	seccKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate SECC key: %w", err)
	}
	seccTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "secc.evpnc.local", Organization: []string{"EV_PNC Test SECC"}},
		NotBefore:    now.Add(-24 * time.Hour),
		NotAfter:     now.Add(365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost", "secc.evpnc.local"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	seccDER, err := x509.CreateCertificate(rand.Reader, seccTmpl, rootCert, &seccKey.PublicKey, rootKey)
	if err != nil {
		return nil, fmt.Errorf("create SECC cert: %w", err)
	}
	seccCert, err := x509.ParseCertificate(seccDER)
	if err != nil {
		return nil, err
	}

	rootPool := x509.NewCertPool()
	rootPool.AddCert(rootCert)

	return &TestPKI{
		V2GRootCert: rootCert,
		V2GRootKey:  rootKey,
		V2GRootPool: rootPool,
		MOSubCACert: moCert,
		MOSubCAKey:  moKey,
		SECCCert: tls.Certificate{
			Certificate: [][]byte{seccDER, rootDER},
			PrivateKey:  seccKey,
			Leaf:        seccCert,
		},
		RevokedHexes: map[string]bool{},
		nextSerial:   100,
	}, nil
}

// IssueEVCCContract signs an EVCC contract certificate (CN=EMAID) under the MO Sub-CA.
func (p *TestPKI) IssueEVCCContract(emaid string, notBefore, notAfter time.Time) (*EVCCContractBundle, error) {
	if strings.TrimSpace(emaid) == "" {
		return nil, fmt.Errorf("emaid is required")
	}
	p.mu.Lock()
	p.nextSerial++
	ser := p.nextSerial
	p.mu.Unlock()

	evKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate EVCC key: %w", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(ser),
		Subject:      pkix.Name{CommonName: emaid, Organization: []string{"EV_PNC Test MO"}},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.MOSubCACert, &evKey.PublicKey, p.MOSubCAKey)
	if err != nil {
		return nil, fmt.Errorf("sign EVCC contract cert: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &EVCCContractBundle{
		EMAID:     emaid,
		SerialHex: fmt.Sprintf("%x", leaf.SerialNumber),
		Leaf:      leaf,
		TLSCert: tls.Certificate{
			Certificate: [][]byte{der, p.MOSubCACert.Raw},
			PrivateKey:  evKey,
			Leaf:        leaf,
		},
	}, nil
}

// RevokeSerial adds a certificate serial hex to the test PKI CRL.
func (p *TestPKI) RevokeSerial(serialHex string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.RevokedHexes[serialHex] = true
}

// IsRevoked reports whether serialHex is present on the test PKI CRL.
func (p *TestPKI) IsRevoked(serialHex string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.RevokedHexes[serialHex]
}

// RunEVCCSECCSession executes an end-to-end TLS 1.3 mTLS EVCC <-> SECC ISO 15118 Plug&Charge
// session against the provided TestPKI and emits an OCPI 2.2.1 Session and CDR on completion.
func RunEVCCSECCSession(pki *TestPKI, evcc *EVCCContractBundle, req SimulationRequest) (SimulationResult, error) {
	var res SimulationResult
	if pki == nil || evcc == nil {
		return res, fmt.Errorf("pki and evcc contract bundle are required")
	}
	if req.EnergyKwh <= 0 || req.PricePerKwh <= 0 {
		return res, fmt.Errorf("energy_kwh and price_per_kwh must be positive")
	}
	now := req.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ver := req.ISO15118Version
	if ver == "" {
		ver = "ISO_15118_2"
	}
	if req.Duration <= 0 {
		req.Duration = 20 * time.Minute
	}
	if req.SessionID == "" {
		req.SessionID = "SES-ISO15118-001"
	}

	var stagesMu sync.Mutex
	var stages []string
	recordStage := func(s string) {
		stagesMu.Lock()
		stages = append(stages, s)
		stagesMu.Unlock()
	}

	seccMux := http.NewServeMux()
	seccMux.HandleFunc("POST /iso15118/session", func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "unverified client certificate", http.StatusUnauthorized)
			return
		}
		peer := r.TLS.PeerCertificates[0]
		serialHex := fmt.Sprintf("%x", peer.SerialNumber)
		if pki.IsRevoked(serialHex) {
			http.Error(w, "certificate revoked in CRL", http.StatusForbidden)
			return
		}
		var body struct {
			Stage   string  `json:"stage"`
			Version string  `json:"version"`
			Energy  float64 `json:"energy_kwh"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		recordStage(body.Stage)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"stage":   body.Stage,
			"emaid":   peer.Subject.CommonName,
			"version": body.Version,
			"status":  "OK",
		})
	})

	seccSrv := httptest.NewUnstartedServer(seccMux)
	seccSrv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{pki.SECCCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pki.V2GRootPool,
		Time:         func() time.Time { return now },
	}
	seccSrv.StartTLS()
	defer seccSrv.Close()

	evccClient := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion:   tls.VersionTLS13,
				RootCAs:      pki.V2GRootPool,
				Certificates: []tls.Certificate{evcc.TLSCert},
				Time:         func() time.Time { return now },
			},
		},
	}
	defer evccClient.CloseIdleConnections()

	protocolStages := []string{
		"SessionSetup",
		"ServiceDiscovery",
		"PaymentServiceSelection",
		"ContractAuthentication",
		"PowerDeliveryStart",
		"MeteringReceipt",
		"SessionStop",
	}
	var verifiedEMAID string
	for _, stg := range protocolStages {
		payload, _ := json.Marshal(map[string]any{
			"stage":      stg,
			"version":    ver,
			"energy_kwh": req.EnergyKwh,
		})
		httpReq, _ := http.NewRequest(http.MethodPost, seccSrv.URL+"/iso15118/session", bytes.NewReader(payload))
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := evccClient.Do(httpReq)
		if err != nil {
			return res, fmt.Errorf("EVCC->SECC mTLS stage %s failed: %w", stg, err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return res, fmt.Errorf("SECC rejected stage %s with HTTP %d", stg, resp.StatusCode)
		}
		var ack map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&ack)
		resp.Body.Close()
		verifiedEMAID, _ = ack["emaid"].(string)
	}

	endTime := now.Add(req.Duration)
	totalCost := math.Round(req.EnergyKwh*req.PricePerKwh*100) / 100
	ocSession := &OCPISession{
		ID:            req.SessionID,
		CountryCode:   req.CountryCode,
		PartyID:       req.PartyID,
		StartDateTime: now.UTC().Format(time.RFC3339),
		EndDateTime:   endTime.UTC().Format(time.RFC3339),
		Kwh:           req.EnergyKwh,
		AuthMethod:    "AUTH_REQUEST",
		EMAID:         verifiedEMAID,
		LocationID:    req.LocationID,
		EvseUID:       req.EvseUID,
		Currency:      "TRY",
		TotalCost:     totalCost,
		Status:        "COMPLETED",
		LastUpdated:   endTime.UTC().Format(time.RFC3339),
	}
	ocCDR := &OCPICDR{
		ID:            "CDR-" + req.SessionID,
		SessionID:     req.SessionID,
		CountryCode:   req.CountryCode,
		PartyID:       req.PartyID,
		StartDateTime: ocSession.StartDateTime,
		EndDateTime:   ocSession.EndDateTime,
		AuthMethod:    "AUTH_REQUEST",
		EMAID:         verifiedEMAID,
		LocationID:    req.LocationID,
		EvseUID:       req.EvseUID,
		Currency:      "TRY",
		TotalCost:     totalCost,
		TotalEnergy:   req.EnergyKwh,
		TotalTime:     math.Round(req.Duration.Hours()*1000) / 1000,
		LastUpdated:   ocSession.LastUpdated,
	}

	if req.OCPIBaseURL != "" {
		ocpiClient := req.OCPIClient
		if ocpiClient == nil {
			ocpiClient = &http.Client{Timeout: 10 * time.Second}
		}
		base := strings.TrimRight(req.OCPIBaseURL, "/")
		sessBytes, _ := json.Marshal(ocSession)
		putReq, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/ocpi/2.2.1/sessions/%s/%s/%s", base, req.CountryCode, req.PartyID, ocSession.ID), bytes.NewReader(sessBytes))
		putReq.Header.Set("Content-Type", "application/json")
		putResp, err := ocpiClient.Do(putReq)
		if err != nil {
			return res, fmt.Errorf("emit OCPI session: %w", err)
		}
		putResp.Body.Close()
		if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
			return res, fmt.Errorf("OCPI session receiver returned HTTP %d", putResp.StatusCode)
		}

		cdrBytes, _ := json.Marshal(ocCDR)
		postReq, _ := http.NewRequest(http.MethodPost, base+"/ocpi/2.2.1/cdrs", bytes.NewReader(cdrBytes))
		postReq.Header.Set("Content-Type", "application/json")
		postResp, err := ocpiClient.Do(postReq)
		if err != nil {
			return res, fmt.Errorf("emit OCPI CDR: %w", err)
		}
		postResp.Body.Close()
		if postResp.StatusCode < 200 || postResp.StatusCode >= 300 {
			return res, fmt.Errorf("OCPI CDR receiver returned HTTP %d", postResp.StatusCode)
		}
	}

	return SimulationResult{
		SessionID:       req.SessionID,
		EMAID:           verifiedEMAID,
		ISO15118Version: ver,
		TLSVerified:     true,
		Stages:          stages,
		OCSession:       ocSession,
		OCCDR:           ocCDR,
	}, nil
}
