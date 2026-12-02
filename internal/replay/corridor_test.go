package replay

import (
	"testing"
	"time"

	"github.com/COPUR/EV_PNC_simulator/internal/iso15118"
)

func replayCert(now time.Time) *iso15118.ContractCertificate {
	return &iso15118.ContractCertificate{
		EMAID:           "TR-TST-C00001-9",
		PCID:            "PCID-0001",
		IssuerCN:        "EV-PNC-MO-CA-1",
		SerialNumber:    "SER-OK-1",
		Pool:            "GIREVE_CCP",
		NotBefore:       now.Add(-30 * 24 * time.Hour),
		NotAfter:        now.Add(365 * 24 * time.Hour),
		ISO15118Version: "ISO_15118_2",
		ChainTrusted:    true,
	}
}

func TestIstanbulAnkaraHappyPathWithPnC(t *testing.T) {
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	veh := DefaultVehicle()
	veh.InitialSoc = 0.75
	rep := ReplayIstanbulAnkaraTrip(veh, nil, replayCert(now), nil, now)
	if !rep.Completed || rep.ArrivalSoc < 0.15 {
		t.Fatalf("expected completed trip with arrival>=0.15, got %+v", rep)
	}
	if rep.PncAttempts < 1 || rep.PncSuccesses != rep.PncAttempts {
		t.Fatalf("expected all PnC attempts to succeed, got %+v", rep)
	}
	if rep.FallbacksUsed != 0 || rep.Reroutes != 0 {
		t.Fatalf("expected zero fallbacks/reroutes, got %+v", rep)
	}
}

func TestIstanbulAnkaraPoolUnreachableAndOutOfOrderReroute(t *testing.T) {
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	veh := DefaultVehicle()
	veh.InitialSoc = 0.75
	rep := ReplayIstanbulAnkaraTrip(veh, nil, replayCert(now), map[string]string{
		"TR*TRG*E30002": "evse_out_of_order",
		"TR*ESR*E30003": "pnc_pool_unreachable",
	}, now)
	if !rep.Completed || rep.Reroutes < 1 || rep.FallbacksUsed < 1 {
		t.Fatalf("expected reroute & fallback completion, got %+v", rep)
	}
	var sawFallback, sawReroute bool
	for _, ev := range rep.Events {
		if ev["action"] == "pnc_fallback" && ev["failure_class"] == "pool_not_reachable" {
			sawFallback = true
		}
		if ev["action"] == "reroute_skip" {
			sawReroute = true
		}
	}
	if !sawFallback || !sawReroute {
		t.Fatalf("missing expected events: sawFallback=%v sawReroute=%v events=%+v", sawFallback, sawReroute, rep.Events)
	}
}

func TestIstanbulAnkaraRevokedCertFallsBackToGuest(t *testing.T) {
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	veh := DefaultVehicle()
	veh.InitialSoc = 0.55
	rep := ReplayIstanbulAnkaraTrip(veh, nil, replayCert(now), map[string]string{
		"TR*ESR*E30003": "pnc_cert_revoked",
	}, now)
	if !rep.Completed {
		t.Fatalf("expected completed trip, got %+v", rep)
	}
	for _, ev := range rep.Events {
		if ev["fallback"] == "GUEST" {
			return
		}
	}
	t.Fatalf("expected GUEST fallback event, got %+v", rep.Events)
}
