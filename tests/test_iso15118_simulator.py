"""Tests for the ISO 15118 EV/SECC Plug&Charge handshake, CRL/chain validation, and fallback."""

from __future__ import annotations

from datetime import UTC, datetime, timedelta

from ev_pnc_simulator.iso15118 import (
    CertificatePool,
    ContractCertificate,
    SeccConfig,
    run_pnc_handshake,
)


def _sample_cert(*, now: datetime, serial: str = "SER-100", pool: str = "GIREVE_CCP", expired: bool = False) -> ContractCertificate:
    return ContractCertificate(
        emaid="TR-TST-C00001-9",
        pcid="PCID-0001",
        issuer_cn="EV-PNC-MO-CA-1",
        serial_number=serial,
        pool=pool,
        not_before=now - timedelta(days=30),
        not_after=now - timedelta(days=1) if expired else now + timedelta(days=365),
    )


def test_iso15118_successful_handshake():
    now = datetime(2026, 11, 15, 10, 0, tzinfo=UTC)
    res = run_pnc_handshake(
        secc=SeccConfig(evse_uid="TR*ZES*E30001"),
        cert=_sample_cert(now=now),
        pools={"GIREVE_CCP": CertificatePool("GIREVE_CCP")},
        now=now,
    )
    assert res.outcome == "success"
    assert res.failure_class is None
    assert res.fallback_options == ()
    assert res.steps[-1]["status"] == "ENERGY_FLOWING"


def test_iso15118_revoked_and_expired_certs_trigger_fallback():
    now = datetime(2026, 11, 15, 10, 0, tzinfo=UTC)
    revoked_res = run_pnc_handshake(
        secc=SeccConfig(evse_uid="TR*ZES*E30001"),
        cert=_sample_cert(now=now, serial="SER-REVOKED"),
        pools={"GIREVE_CCP": CertificatePool("GIREVE_CCP", revoked_serials={"SER-REVOKED"})},
        now=now,
    )
    assert revoked_res.outcome == "failed"
    assert revoked_res.failure_class == "certificate_expired_or_revoked"
    assert set(revoked_res.fallback_options) == {"app_start", "guest_start"}

    expired_res = run_pnc_handshake(
        secc=SeccConfig(evse_uid="TR*ZES*E30001"),
        cert=_sample_cert(now=now, expired=True),
        pools={"GIREVE_CCP": CertificatePool("GIREVE_CCP")},
        now=now,
    )
    assert expired_res.failure_class == "certificate_expired_or_revoked"


def test_iso15118_pool_unreachable_and_missing_cert_and_evse_software():
    now = datetime(2026, 11, 15, 10, 0, tzinfo=UTC)
    unreachable = run_pnc_handshake(
        secc=SeccConfig(evse_uid="TR*ZES*E30001"),
        cert=_sample_cert(now=now),
        pools={"GIREVE_CCP": CertificatePool("GIREVE_CCP", reachable=False)},
        now=now,
    )
    assert unreachable.failure_class == "pool_not_reachable"
    assert unreachable.fallback_options == ("app_start", "guest_start")

    missing = run_pnc_handshake(
        secc=SeccConfig(evse_uid="TR*ZES*E30001"),
        cert=None,
        pools={"GIREVE_CCP": CertificatePool("GIREVE_CCP")},
        now=now,
    )
    assert missing.failure_class == "certificate_not_found"

    sw_fault = run_pnc_handshake(
        secc=SeccConfig(evse_uid="TR*ZES*E30001", firmware_ok=False),
        cert=_sample_cert(now=now),
        pools={"GIREVE_CCP": CertificatePool("GIREVE_CCP")},
        now=now,
    )
    assert sw_fault.failure_class == "evse_software"
