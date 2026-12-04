package iso15118

import (
	"testing"
	"time"
)

func sampleCert(now time.Time, serial, pool string, expired bool) *ContractCertificate {
	notAfter := now.Add(365 * 24 * time.Hour)
	if expired {
		notAfter = now.Add(-24 * time.Hour)
	}
	return &ContractCertificate{
		EMAID:           "TR-TST-C00001-9",
		PCID:            "PCID-0001",
		IssuerCN:        "EV-PNC-MO-CA-1",
		SerialNumber:    serial,
		Pool:            pool,
		NotBefore:       now.Add(-30 * 24 * time.Hour),
		NotAfter:        notAfter,
		ISO15118Version: "ISO_15118_2",
		ChainTrusted:    true,
	}
}

func TestISO15118SuccessfulHandshake(t *testing.T) {
	now := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	res := RunPncHandshake(
		DefaultSeccConfig("TR*ZES*E30001"),
		sampleCert(now, "SER-100", "GIREVE_CCP", false),
		map[string]*CertificatePool{"GIREVE_CCP": {Name: "GIREVE_CCP", Reachable: true}},
		now,
		"app_start",
	)
	if res.Outcome != "success" || res.FailureClass != "" || len(res.FallbackOptions) != 0 {
		t.Fatalf("unexpected handshake result: %+v", res)
	}
	if len(res.Steps) == 0 || !res.Steps[len(res.Steps)-1].OK {
		t.Fatalf("expected OK final step, got %+v", res.Steps)
	}
}

func TestISO15118RevokedAndExpiredTriggerFallback(t *testing.T) {
	now := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	revokedRes := RunPncHandshake(
		DefaultSeccConfig("TR*ZES*E30001"),
		sampleCert(now, "SER-REVOKED", "GIREVE_CCP", false),
		map[string]*CertificatePool{
			"GIREVE_CCP": {Name: "GIREVE_CCP", Reachable: true, RevokedSerials: map[string]bool{"SER-REVOKED": true}},
		},
		now,
		"app_start",
	)
	if revokedRes.Outcome != "failed" || revokedRes.FailureClass != "certificate_expired_or_revoked" {
		t.Fatalf("expected certificate_expired_or_revoked, got %+v", revokedRes)
	}
	if len(revokedRes.FallbackOptions) != 2 {
		t.Fatalf("expected 2 fallback options, got %v", revokedRes.FallbackOptions)
	}

	expiredRes := RunPncHandshake(
		DefaultSeccConfig("TR*ZES*E30001"),
		sampleCert(now, "SER-100", "GIREVE_CCP", true),
		map[string]*CertificatePool{"GIREVE_CCP": {Name: "GIREVE_CCP", Reachable: true}},
		now,
		"app_start",
	)
	if expiredRes.FailureClass != "certificate_expired_or_revoked" {
		t.Fatalf("expected expired cert failure, got %+v", expiredRes)
	}
}

func TestISO15118PoolUnreachableMissingCertAndEvseSoftware(t *testing.T) {
	now := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)

	unreachable := RunPncHandshake(
		DefaultSeccConfig("TR*ZES*E30001"),
		sampleCert(now, "SER-100", "GIREVE_CCP", false),
		map[string]*CertificatePool{"GIREVE_CCP": {Name: "GIREVE_CCP", Reachable: false}},
		now,
		"app_start",
	)
	if unreachable.FailureClass != "pool_not_reachable" || len(unreachable.FallbackOptions) != 2 {
		t.Fatalf("expected pool_not_reachable, got %+v", unreachable)
	}

	missing := RunPncHandshake(
		DefaultSeccConfig("TR*ZES*E30001"),
		nil,
		map[string]*CertificatePool{"GIREVE_CCP": {Name: "GIREVE_CCP", Reachable: true}},
		now,
		"app_start",
	)
	if missing.FailureClass != "certificate_not_found" {
		t.Fatalf("expected certificate_not_found, got %+v", missing)
	}

	secc := DefaultSeccConfig("TR*ZES*E30001")
	secc.FirmwareOK = false
	swFault := RunPncHandshake(
		secc,
		sampleCert(now, "SER-100", "GIREVE_CCP", false),
		map[string]*CertificatePool{"GIREVE_CCP": {Name: "GIREVE_CCP", Reachable: true}},
		now,
		"app_start",
	)
	if swFault.FailureClass != "evse_software" {
		t.Fatalf("expected evse_software, got %+v", swFault)
	}
	if pool := DefaultPool("HUBJECT_CCP"); pool.Name != "HUBJECT_CCP" || !pool.Reachable {
		t.Fatalf("unexpected DefaultPool: %+v", pool)
	}
}
