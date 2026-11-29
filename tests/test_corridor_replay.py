"""Tests for the multi-stop Istanbul-Ankara corridor trip replay with failure injection."""

from __future__ import annotations

from datetime import UTC, datetime, timedelta

from ev_pnc_simulator.iso15118 import ContractCertificate
from ev_pnc_simulator.replay import VehicleProfile, replay_istanbul_ankara_trip


def _cert(now: datetime) -> ContractCertificate:
    return ContractCertificate(
        emaid="TR-TST-C00001-9",
        pcid="PCID-0001",
        issuer_cn="EV-PNC-MO-CA-1",
        serial_number="SER-OK-1",
        pool="GIREVE_CCP",
        not_before=now - timedelta(days=30),
        not_after=now + timedelta(days=365),
    )


def test_istanbul_ankara_happy_path_with_pnc():
    now = datetime(2026, 11, 15, 9, 0, tzinfo=UTC)
    rep = replay_istanbul_ankara_trip(
        vehicle=VehicleProfile(initial_soc=0.75),
        cert=_cert(now),
        start_time=now,
    )
    assert rep.completed is True
    assert rep.arrival_soc >= 0.15
    assert rep.pnc_attempts >= 1 and rep.pnc_successes == rep.pnc_attempts
    assert rep.fallbacks_used == 0 and rep.reroutes == 0


def test_istanbul_ankara_pnc_pool_unreachable_and_out_of_order_reroute():
    now = datetime(2026, 11, 15, 9, 0, tzinfo=UTC)
    rep = replay_istanbul_ankara_trip(
        vehicle=VehicleProfile(initial_soc=0.75),
        cert=_cert(now),
        faults={
            "TR*TRG*E30002": "evse_out_of_order",  # Sakarya skipped -> reroute
            "TR*ESR*E30003": "pnc_pool_unreachable",  # Duzce PnC fails -> fallback to APP_USER
        },
        start_time=now,
    )
    assert rep.completed is True
    assert rep.reroutes >= 1
    assert rep.fallbacks_used >= 1
    assert any(ev.get("action") == "pnc_fallback" and ev.get("failure_class") == "pool_not_reachable" for ev in rep.events)
    assert any(ev.get("action") == "reroute_skip" for ev in rep.events)


def test_istanbul_ankara_revoked_cert_falls_back_to_guest():
    now = datetime(2026, 11, 15, 9, 0, tzinfo=UTC)
    rep = replay_istanbul_ankara_trip(
        vehicle=VehicleProfile(initial_soc=0.55),
        cert=_cert(now),
        faults={"TR*ESR*E30003": "pnc_cert_revoked"},
        start_time=now,
    )
    assert rep.completed is True
    assert any(ev.get("fallback") == "GUEST" for ev in rep.events)
