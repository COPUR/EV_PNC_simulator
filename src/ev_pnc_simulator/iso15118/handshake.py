"""ISO 15118-2 / 15118-20 Plug&Charge handshake simulator with cert chain/CRL check and fallback."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import UTC, datetime

FAILURE_CLASSES = (
    "certificate_not_found",
    "certificate_expired_or_revoked",
    "pool_not_reachable",
    "evse_software",
    "authorization_rejected",
    "other",
)


@dataclass(frozen=True)
class ContractCertificate:
    emaid: str
    pcid: str
    issuer_cn: str
    serial_number: str
    pool: str
    not_before: datetime
    not_after: datetime
    iso15118_version: str = "ISO_15118_2"
    chain_trusted: bool = True


@dataclass
class CertificatePool:
    name: str
    reachable: bool = True
    trusted_issuers: set[str] = field(default_factory=lambda: {"EV-PNC-MO-CA-1"})
    revoked_serials: set[str] = field(default_factory=set)


@dataclass
class SeccConfig:
    evse_uid: str
    supported_versions: tuple[str, ...] = ("ISO_15118_2",)
    supported_pools: tuple[str, ...] = ("GIREVE_CCP", "HUBJECT_CCP")
    pnc_enabled: bool = True
    firmware_ok: bool = True
    rejected_emaids: set[str] = field(default_factory=set)


@dataclass(frozen=True)
class HandshakeResult:
    evse_uid: str
    outcome: str  # "success" | "failed"
    iso15118_version: str | None
    pool: str | None
    failure_class: str | None
    fallback_options: tuple[str, ...]
    cable_to_energy_s: float
    steps: list[dict]


def run_pnc_handshake(
    *,
    secc: SeccConfig,
    cert: ContractCertificate | None,
    pools: dict[str, CertificatePool],
    now: datetime | None = None,
    preferred_fallback: str = "app_start",
) -> HandshakeResult:
    """Execute EV -> SECC -> MO/CCP Plug&Charge handshake with CRL/chain validation and fallback."""
    at = (now or datetime.now(UTC)).astimezone(UTC)
    steps: list[dict] = []

    def _fail(failure_class: str, detail: str, latency_s: float) -> HandshakeResult:
        opts = ("app_start", "guest_start") if preferred_fallback == "app_start" else ("guest_start", "app_start")
        return HandshakeResult(
            evse_uid=secc.evse_uid,
            outcome="failed",
            iso15118_version=cert.iso15118_version if cert else None,
            pool=cert.pool if cert else None,
            failure_class=failure_class,
            fallback_options=opts,
            cable_to_energy_s=latency_s,
            steps=steps + [{"stage": "FallbackOffered", "ok": True, "detail": detail, "options": list(opts)}],
        )

    # 1. SessionSetup & ServiceDiscovery
    if not secc.firmware_ok:
        steps.append({"stage": "SessionSetup", "ok": False, "detail": "SECC firmware fault"})
        return _fail("evse_software", "SECC firmware fault", 2.0)
    steps.append({"stage": "SessionSetup", "ok": True})

    if not secc.pnc_enabled:
        steps.append({"stage": "ServiceDiscovery", "ok": False, "detail": "PnC disabled on EVSE"})
        return _fail("evse_software", "EVSE does not advertise Contract payment", 3.0)
    steps.append({"stage": "ServiceDiscovery", "ok": True, "versions": list(secc.supported_versions)})

    # 2. PaymentServiceSelection & Contract certificate presence
    if cert is None:
        steps.append({"stage": "PaymentServiceSelection", "ok": False, "detail": "No contract certificate on EV"})
        return _fail("certificate_not_found", "no contract certificate presented", 4.0)

    if cert.iso15118_version not in secc.supported_versions:
        steps.append({"stage": "PaymentServiceSelection", "ok": False, "detail": "ISO 15118 version mismatch"})
        return _fail("evse_software", f"EVSE lacks {cert.iso15118_version}", 4.5)
    steps.append({"stage": "PaymentServiceSelection", "ok": True, "emaid": cert.emaid})

    # 3. Certificate chain + validity window + CRL check
    pool = pools.get(cert.pool)
    if not cert.chain_trusted or (pool is not None and cert.issuer_cn not in pool.trusted_issuers):
        steps.append({"stage": "CertificateChainCheck", "ok": False, "detail": "untrusted issuer chain"})
        return _fail("certificate_expired_or_revoked", "untrusted certificate chain", 6.0)

    if at < cert.not_before.astimezone(UTC) or at > cert.not_after.astimezone(UTC):
        steps.append({"stage": "CertificateChainCheck", "ok": False, "detail": "certificate outside validity window"})
        return _fail("certificate_expired_or_revoked", "certificate expired or not yet valid", 6.5)

    if pool is not None and cert.serial_number in pool.revoked_serials:
        steps.append({"stage": "CRLCheck", "ok": False, "detail": f"serial {cert.serial_number} revoked"})
        return _fail("certificate_expired_or_revoked", "certificate revoked in CRL", 7.0)
    steps.append({"stage": "CertificateChainCheck", "ok": True, "serial": cert.serial_number})

    # 4. Pool reachability & CPO authorization
    if cert.pool not in secc.supported_pools or pool is None or not pool.reachable:
        steps.append({"stage": "PoolLookup", "ok": False, "detail": f"pool {cert.pool} unreachable"})
        return _fail("pool_not_reachable", f"CPO cannot reach {cert.pool}", 12.0)

    if cert.emaid in secc.rejected_emaids:
        steps.append({"stage": "Authorization", "ok": False, "detail": "EMAID blocked or no consent"})
        return _fail("authorization_rejected", "authorization rejected for EMAID", 14.0)
    steps.append({"stage": "PoolLookup", "ok": True, "pool": cert.pool})

    # 5. PowerDelivery
    steps.append({"stage": "PowerDelivery", "ok": True, "status": "ENERGY_FLOWING"})
    return HandshakeResult(
        evse_uid=secc.evse_uid,
        outcome="success",
        iso15118_version=cert.iso15118_version,
        pool=cert.pool,
        failure_class=None,
        fallback_options=(),
        cable_to_energy_s=18.5,
        steps=steps,
    )
