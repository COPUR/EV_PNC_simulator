"""Multi-stop Istanbul-Ankara corridor trip replay using CPO OCPI & ISO 15118 simulators."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta

from ..cpo.sim import CpoSimulator
from ..iso15118.handshake import CertificatePool, ContractCertificate, SeccConfig, run_pnc_handshake
from ..mockcore import Mock

TOTAL_ROUTE_KM = 450.0


@dataclass(frozen=True)
class CorridorStop:
    stop_id: str
    name: str
    km_from_start: float
    location_id: str
    evse_uid: str
    max_power_kw: float
    pnc_supported: bool
    pool: str = "GIREVE_CCP"


@dataclass(frozen=True)
class VehicleProfile:
    battery_kwh: float = 77.0
    initial_soc: float = 0.85
    consumption_kwh_per_km: float = 0.21
    min_reserve_soc: float = 0.15
    target_departure_soc: float = 0.80


@dataclass
class TripReplayReport:
    corridor: str
    total_distance_km: float
    completed: bool
    arrival_soc: float
    total_energy_charged_kwh: float
    total_charging_minutes: float
    pnc_attempts: int
    pnc_successes: int
    fallbacks_used: int
    reroutes: int
    stops_charged: list[str] = field(default_factory=list)
    events: list[dict] = field(default_factory=list)
    failure_reason: str | None = None


def default_istanbul_ankara_stops() -> list[CorridorStop]:
    return [
        CorridorStop("STP-SAKARYA", "Sakarya Oksijen", 135.0, "LOC-SAKARYA-01", "TR*TRG*E30002", 300.0, False),
        CorridorStop("STP-DUZCE", "Duzce Kaynasli", 215.0, "LOC-DUZCE-01", "TR*ESR*E30003", 180.0, True),
        CorridorStop("STP-BOLU", "Bolu Highway Oksijen", 255.0, "LOC-BOLU-01", "TR*ZES*E30001", 180.0, True),
    ]


def _ensure_stop_in_cpo(cpo: CpoSimulator, stop: CorridorStop, ts: str) -> None:
    loc, evse = cpo.find_evse(stop.location_id, stop.evse_uid)
    if loc is not None and evse is not None:
        return
    cpo.locations.append(
        {
            "country_code": "TR",
            "party_id": stop.evse_uid.split("*")[1] if "*" in stop.evse_uid else "CPO",
            "id": stop.location_id,
            "publish": True,
            "name": stop.name,
            "address": "O-4 Anadolu Otoyolu",
            "city": stop.name.split()[0],
            "country": "TUR",
            "coordinates": {"latitude": "40.7700", "longitude": "31.1600"},
            "evses": [
                {
                    "uid": stop.evse_uid,
                    "evse_id": stop.evse_uid,
                    "status": "AVAILABLE",
                    "capabilities": ["ISO_15118_2_PLUG_AND_CHARGE", "REMOTE_START_STOP_CAPABLE"]
                    if stop.pnc_supported
                    else ["REMOTE_START_STOP_CAPABLE"],
                    "connectors": [
                        {
                            "id": "1",
                            "standard": "IEC_62196_T2_COMBO",
                            "format": "CABLE",
                            "power_type": "DC",
                            "max_voltage": 920,
                            "max_amperage": 400,
                            "max_electric_power": int(stop.max_power_kw * 1000),
                            "tariff_ids": ["TAR-TR-DC-180"],
                            "last_updated": ts,
                        }
                    ],
                    "last_updated": ts,
                }
            ],
            "time_zone": "Europe/Istanbul",
            "last_updated": ts,
        }
    )


def replay_istanbul_ankara_trip(
    *,
    vehicle: VehicleProfile | None = None,
    stops: list[CorridorStop] | None = None,
    cert: ContractCertificate | None = None,
    faults: dict[str, str] | None = None,
    start_time: datetime | None = None,
) -> TripReplayReport:
    """Replay an Istanbul -> Ankara multi-stop trip with optional per-EVSE failure injection.

    Supported fault values keyed by evse_uid:
      - "evse_out_of_order": EVSE is OUTOFORDER; planner skips and reroutes to next viable stop
      - "pnc_pool_unreachable": ISO 15118 pool unreachable; falls back to OCPI app/guest start
      - "pnc_cert_revoked": certificate serial revoked in CRL; falls back to guest start
      - "cpo_command_rejected": CPO START_SESSION rejected; reroutes to next stop
    """
    veh = vehicle or VehicleProfile()
    route_stops = sorted(stops or default_istanbul_ankara_stops(), key=lambda s: s.km_from_start)
    injected = faults or {}
    now = (start_time or datetime(2026, 11, 15, 9, 0, tzinfo=UTC)).astimezone(UTC)
    ts = now.strftime("%Y-%m-%dT%H:%M:%SZ")

    cpo = CpoSimulator(mock=Mock("cpo-replay"))
    for s in route_stops:
        _ensure_stop_in_cpo(cpo, s, ts)
        if injected.get(s.evse_uid) == "evse_out_of_order":
            _, evse = cpo.find_evse(s.location_id, s.evse_uid)
            if evse is not None:
                evse["status"] = "OUTOFORDER"

    soc = veh.initial_soc
    cur_km = 0.0
    events: list[dict] = []
    stops_charged: list[str] = []
    pnc_attempts = 0
    pnc_successes = 0
    fallbacks = 0
    reroutes = 0
    total_kwh = 0.0
    total_charge_min = 0.0

    # Walk route segments; decide whether to charge at each reachable stop before next leg
    idx = 0
    while idx < len(route_stops):
        stop = route_stops[idx]
        leg_km = stop.km_from_start - cur_km
        soc -= (leg_km * veh.consumption_kwh_per_km) / veh.battery_kwh
        cur_km = stop.km_from_start
        now = now + timedelta(minutes=int(leg_km / 1.6))

        if soc < veh.min_reserve_soc:
            return TripReplayReport(
                corridor="Istanbul-Ankara",
                total_distance_km=TOTAL_ROUTE_KM,
                completed=False,
                arrival_soc=round(soc, 4),
                total_energy_charged_kwh=round(total_kwh, 3),
                total_charging_minutes=round(total_charge_min, 2),
                pnc_attempts=pnc_attempts,
                pnc_successes=pnc_successes,
                fallbacks_used=fallbacks,
                reroutes=reroutes,
                stops_charged=stops_charged,
                events=events,
                failure_reason=f"depleted below reserve before {stop.stop_id}",
            )

        # Look ahead: do we need to charge here to reach either next stop or Ankara with reserve?
        next_target_km = route_stops[idx + 1].km_from_start if idx + 1 < len(route_stops) else TOTAL_ROUTE_KM
        needed_soc_next = ((next_target_km - cur_km) * veh.consumption_kwh_per_km) / veh.battery_kwh + veh.min_reserve_soc
        needed_soc_dest = ((TOTAL_ROUTE_KM - cur_km) * veh.consumption_kwh_per_km) / veh.battery_kwh + veh.min_reserve_soc

        # If we already have enough SoC to reach Ankara with reserve, skip stop
        if soc >= needed_soc_dest:
            events.append({"stop": stop.stop_id, "action": "pass_through", "soc": round(soc, 3)})
            idx += 1
            continue

        fault = injected.get(stop.evse_uid)
        _, evse = cpo.find_evse(stop.location_id, stop.evse_uid)
        if evse is None or evse["status"] != "AVAILABLE":
            # Skip if next stop is still reachable within reserve, otherwise fail
            if soc >= needed_soc_next:
                reroutes += 1
                events.append({"stop": stop.stop_id, "action": "reroute_skip", "reason": "evse_out_of_order"})
                idx += 1
                continue
            return TripReplayReport(
                corridor="Istanbul-Ankara",
                total_distance_km=TOTAL_ROUTE_KM,
                completed=False,
                arrival_soc=round(soc, 4),
                total_energy_charged_kwh=round(total_kwh, 3),
                total_charging_minutes=round(total_charge_min, 2),
                pnc_attempts=pnc_attempts,
                pnc_successes=pnc_successes,
                fallbacks_used=fallbacks,
                reroutes=reroutes,
                stops_charged=stops_charged,
                events=events,
                failure_reason=f"stranded at {stop.stop_id}: EVSE unavailable and cannot reach next stop",
            )

        # Attempt Plug&Charge if supported and cert present
        auth_method = "APP_USER"
        if stop.pnc_supported and cert is not None:
            pnc_attempts += 1
            pool_obj = CertificatePool(
                name=cert.pool,
                reachable=(fault != "pnc_pool_unreachable"),
                revoked_serials={cert.serial_number} if fault == "pnc_cert_revoked" else set(),
            )
            secc = SeccConfig(evse_uid=stop.evse_uid, pnc_enabled=True)
            res = run_pnc_handshake(
                secc=secc,
                cert=cert,
                pools={cert.pool: pool_obj},
                now=now,
            )
            if res.outcome == "success":
                pnc_successes += 1
                auth_method = "ISO_15118_PNC"
                events.append({"stop": stop.stop_id, "action": "pnc_success", "pool": cert.pool})
            else:
                fallbacks += 1
                auth_method = "GUEST" if res.failure_class == "certificate_expired_or_revoked" else "APP_USER"
                events.append(
                    {
                        "stop": stop.stop_id,
                        "action": "pnc_fallback",
                        "failure_class": res.failure_class,
                        "fallback": auth_method,
                    }
                )

        if fault == "cpo_command_rejected":
            reroutes += 1
            events.append({"stop": stop.stop_id, "action": "reroute_skip", "reason": "cpo_command_rejected"})
            idx += 1
            continue

        # Start and stop OCPI session on CPO simulator
        cmd_res, sess = cpo.start_session(
            location_id=stop.location_id,
            evse_uid=stop.evse_uid,
            token={"uid": f"TOK-{stop.stop_id}", "type": auth_method},
            now=now,
        )
        if cmd_res != "ACCEPTED" or sess is None:
            reroutes += 1
            events.append({"stop": stop.stop_id, "action": "reroute_skip", "reason": "start_session_rejected"})
            idx += 1
            continue

        delta_soc = max(0.0, veh.target_departure_soc - soc)
        kwh = round(delta_soc * veh.battery_kwh, 3)
        charge_min = max(5.0, round((kwh / min(stop.max_power_kw, 150.0)) * 60.0, 2))
        now = now + timedelta(minutes=int(charge_min))
        stop_res, cdr = cpo.stop_session(sess["id"], kwh=kwh, duration_minutes=int(charge_min), now=now)
        if stop_res != "ACCEPTED" or cdr is None:
            return TripReplayReport(
                corridor="Istanbul-Ankara",
                total_distance_km=TOTAL_ROUTE_KM,
                completed=False,
                arrival_soc=round(soc, 4),
                total_energy_charged_kwh=round(total_kwh, 3),
                total_charging_minutes=round(total_charge_min, 2),
                pnc_attempts=pnc_attempts,
                pnc_successes=pnc_successes,
                fallbacks_used=fallbacks,
                reroutes=reroutes,
                stops_charged=stops_charged,
                events=events,
                failure_reason=f"failed to stop session at {stop.stop_id}",
            )

        soc += kwh / veh.battery_kwh
        total_kwh += kwh
        total_charge_min += charge_min
        stops_charged.append(stop.stop_id)
        events.append(
            {
                "stop": stop.stop_id,
                "action": "charged",
                "auth_method": auth_method,
                "kwh": kwh,
                "cdr_id": cdr["id"],
            }
        )
        idx += 1

    # Final leg to Ankara
    final_km = TOTAL_ROUTE_KM - cur_km
    soc -= (final_km * veh.consumption_kwh_per_km) / veh.battery_kwh
    completed = soc >= veh.min_reserve_soc
    return TripReplayReport(
        corridor="Istanbul-Ankara",
        total_distance_km=TOTAL_ROUTE_KM,
        completed=completed,
        arrival_soc=round(soc, 4),
        total_energy_charged_kwh=round(total_kwh, 3),
        total_charging_minutes=round(total_charge_min, 2),
        pnc_attempts=pnc_attempts,
        pnc_successes=pnc_successes,
        fallbacks_used=fallbacks,
        reroutes=reroutes,
        stops_charged=stops_charged,
        events=events,
        failure_reason=None if completed else "arrived below reserve SoC",
    )
