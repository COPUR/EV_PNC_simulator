// Package iso15118 implements the ISO 15118-2 / 15118-20 Plug&Charge handshake simulator.
package iso15118

import "time"

// ContractCertificate models an EV contract certificate installed on the vehicle.
type ContractCertificate struct {
	EMAID           string
	PCID            string
	IssuerCN        string
	SerialNumber    string
	Pool            string
	NotBefore       time.Time
	NotAfter        time.Time
	ISO15118Version string
	ChainTrusted    bool
}

// CertificatePool models a CSMS/MO certificate pool and CRL revocation list.
type CertificatePool struct {
	Name           string
	Reachable      bool
	TrustedIssuers map[string]bool
	RevokedSerials map[string]bool
}

// SeccConfig configures the SECC charge point handshake capabilities.
type SeccConfig struct {
	EvseUID           string
	SupportedVersions []string
	SupportedPools    []string
	PncEnabled        bool
	FirmwareOK        bool
	RejectedEMAIDs    map[string]bool
}

// Step records one stage in the handshake trace.
type Step struct {
	Stage  string `json:"stage"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// HandshakeResult reports the outcome, failure class, and fallback options.
type HandshakeResult struct {
	EvseUID         string
	Outcome         string // "success" | "failed"
	ISO15118Version string
	Pool            string
	FailureClass    string
	FallbackOptions []string
	CableToEnergyS  float64
	Steps           []Step
}

// DefaultSeccConfig returns a standard ISO 15118-2 SECC configuration.
func DefaultSeccConfig(evseUID string) SeccConfig {
	return SeccConfig{
		EvseUID:           evseUID,
		SupportedVersions: []string{"ISO_15118_2"},
		SupportedPools:    []string{"GIREVE_CCP", "HUBJECT_CCP"},
		PncEnabled:        true,
		FirmwareOK:        true,
	}
}

// DefaultPool returns a reachable trusted certificate pool.
func DefaultPool(name string) *CertificatePool {
	return &CertificatePool{
		Name:           name,
		Reachable:      true,
		TrustedIssuers: map[string]bool{"EV-PNC-MO-CA-1": true},
		RevokedSerials: map[string]bool{},
	}
}

// RunPncHandshake executes EV -> SECC -> MO/CCP Plug&Charge validation with fallback.
func RunPncHandshake(
	secc SeccConfig,
	cert *ContractCertificate,
	pools map[string]*CertificatePool,
	now time.Time,
	preferredFallback string,
) HandshakeResult {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if preferredFallback == "" {
		preferredFallback = "app_start"
	}
	var steps []Step

	fail := func(cls, detail string, latency float64) HandshakeResult {
		opts := []string{"app_start", "guest_start"}
		if preferredFallback != "app_start" {
			opts = []string{"guest_start", "app_start"}
		}
		var ver, poolName string
		if cert != nil {
			ver = cert.ISO15118Version
			poolName = cert.Pool
		}
		steps = append(steps, Step{Stage: "FallbackOffered", OK: true, Detail: detail})
		return HandshakeResult{
			EvseUID:         secc.EvseUID,
			Outcome:         "failed",
			ISO15118Version: ver,
			Pool:            poolName,
			FailureClass:    cls,
			FallbackOptions: opts,
			CableToEnergyS:  latency,
			Steps:           steps,
		}
	}

	if !secc.FirmwareOK {
		steps = append(steps, Step{Stage: "SessionSetup", OK: false, Detail: "SECC firmware fault"})
		return fail("evse_software", "SECC firmware fault", 2.0)
	}
	steps = append(steps, Step{Stage: "SessionSetup", OK: true})

	if !secc.PncEnabled {
		steps = append(steps, Step{Stage: "ServiceDiscovery", OK: false, Detail: "PnC disabled on EVSE"})
		return fail("evse_software", "EVSE does not advertise Contract payment", 3.0)
	}
	steps = append(steps, Step{Stage: "ServiceDiscovery", OK: true})

	if cert == nil {
		steps = append(steps, Step{Stage: "PaymentServiceSelection", OK: false, Detail: "No contract certificate on EV"})
		return fail("certificate_not_found", "no contract certificate presented", 4.0)
	}
	ver := cert.ISO15118Version
	if ver == "" {
		ver = "ISO_15118_2"
	}
	if !contains(secc.SupportedVersions, ver) {
		steps = append(steps, Step{Stage: "PaymentServiceSelection", OK: false, Detail: "ISO 15118 version mismatch"})
		return fail("evse_software", "EVSE lacks "+ver, 4.5)
	}
	steps = append(steps, Step{Stage: "PaymentServiceSelection", OK: true})

	pool := pools[cert.Pool]
	trustedIssuer := pool == nil || len(pool.TrustedIssuers) == 0 || pool.TrustedIssuers[cert.IssuerCN]
	if !cert.ChainTrusted || !trustedIssuer {
		steps = append(steps, Step{Stage: "CertificateChainCheck", OK: false, Detail: "untrusted issuer chain"})
		return fail("certificate_expired_or_revoked", "untrusted certificate chain", 6.0)
	}
	if now.Before(cert.NotBefore.UTC()) || now.After(cert.NotAfter.UTC()) {
		steps = append(steps, Step{Stage: "CertificateChainCheck", OK: false, Detail: "certificate outside validity window"})
		return fail("certificate_expired_or_revoked", "certificate expired or not yet valid", 6.5)
	}
	if pool != nil && pool.RevokedSerials[cert.SerialNumber] {
		steps = append(steps, Step{Stage: "CRLCheck", OK: false, Detail: "serial revoked"})
		return fail("certificate_expired_or_revoked", "certificate revoked in CRL", 7.0)
	}
	steps = append(steps, Step{Stage: "CertificateChainCheck", OK: true})

	if !contains(secc.SupportedPools, cert.Pool) || pool == nil || !pool.Reachable {
		steps = append(steps, Step{Stage: "PoolLookup", OK: false, Detail: "pool unreachable"})
		return fail("pool_not_reachable", "CPO cannot reach "+cert.Pool, 12.0)
	}
	if secc.RejectedEMAIDs[cert.EMAID] {
		steps = append(steps, Step{Stage: "Authorization", OK: false, Detail: "EMAID blocked or no consent"})
		return fail("authorization_rejected", "authorization rejected for EMAID", 14.0)
	}
	steps = append(steps, Step{Stage: "PoolLookup", OK: true})
	steps = append(steps, Step{Stage: "PowerDelivery", OK: true, Detail: "ENERGY_FLOWING"})

	return HandshakeResult{
		EvseUID:         secc.EvseUID,
		Outcome:         "success",
		ISO15118Version: ver,
		Pool:            cert.Pool,
		CableToEnergyS:  18.5,
		Steps:           steps,
	}
}

func contains(items []string, target string) bool {
	for _, it := range items {
		if it == target {
			return true
		}
	}
	return false
}
