"""In-memory OCPI 2.2.1 CPO state machine for corridor pilot simulations."""

from __future__ import annotations

import itertools
from dataclasses import dataclass, field
from datetime import UTC, datetime

from ..mockcore import Mock

VERSION = "2.2.1"


def default_locations() -> list[dict]:
    ts = "2026-10-25T08:00:00Z"
    return [
        {
            "country_code": "TR",
            "party_id": "ZES",
            "id": "LOC-BOLU-01",
            "publish": True,
            "name": "Bolu Highway Oksijen",
            "address": "TEM Otoyolu Km 230",
            "city": "Bolu",
            "country": "TUR",
            "coordinates": {"latitude": "40.7350", "longitude": "31.6061"},
            "evses": [
                {
                    "uid": "TR*ZES*E30001",
                    "evse_id": "TR*ZES*E30001",
                    "status": "AVAILABLE",
                    "capabilities": ["ISO_15118_2_PLUG_AND_CHARGE", "REMOTE_START_STOP_CAPABLE"],
                    "connectors": [
                        {
                            "id": "1",
                            "standard": "IEC_62196_T2_COMBO",
                            "format": "CABLE",
                            "power_type": "DC",
                            "max_voltage": 920,
                            "max_amperage": 400,
                            "max_electric_power": 180000,
                            "tariff_ids": ["TAR-TR-DC-180"],
                            "last_updated": ts,
                        }
                    ],
                    "last_updated": ts,
                }
            ],
            "time_zone": "Europe/Istanbul",
            "last_updated": ts,
        },
        {
            "country_code": "TR",
            "party_id": "TRG",
            "id": "LOC-SAKARYA-01",
            "publish": True,
            "name": "Sakarya Oksijen",
            "address": "Anadolu Otoyolu Km 125",
            "city": "Sakarya",
            "country": "TUR",
            "coordinates": {"latitude": "40.7569", "longitude": "30.3783"},
            "evses": [
                {
                    "uid": "TR*TRG*E30002",
                    "evse_id": "TR*TRG*E30002",
                    "status": "AVAILABLE",
                    "capabilities": ["REMOTE_START_STOP_CAPABLE"],
                    "connectors": [
                        {
                            "id": "1",
                            "standard": "IEC_62196_T2_COMBO",
                            "format": "CABLE",
                            "power_type": "DC",
                            "max_voltage": 920,
                            "max_amperage": 400,
                            "max_electric_power": 300000,
                            "tariff_ids": ["TAR-TR-DC-300"],
                            "last_updated": ts,
                        }
                    ],
                    "last_updated": ts,
                }
            ],
            "time_zone": "Europe/Istanbul",
            "last_updated": ts,
        },
    ]


def default_tariffs() -> list[dict]:
    ts = "2026-10-25T08:00:00Z"
    return [
        {
            "country_code": "TR",
            "party_id": "ZES",
            "id": "TAR-TR-DC-180",
            "currency": "TRY",
            "elements": [{"price_components": [{"type": "ENERGY", "price": 8.5, "vat": 20.0, "step_size": 1}]}],
            "last_updated": ts,
        },
        {
            "country_code": "TR",
            "party_id": "TRG",
            "id": "TAR-TR-DC-300",
            "currency": "TRY",
            "elements": [{"price_components": [{"type": "ENERGY", "price": 9.2, "vat": 20.0, "step_size": 1}]}],
            "last_updated": ts,
        },
    ]


@dataclass
class CpoSimulator:
    mock: Mock
    country_code: str = "TR"
    party_id: str = "CPO"
    base_url: str = "http://testserver"
    bootstrap_token: str = "CPO-TOKEN-A"
    cpo_token: str = "CPO-TOKEN-C"
    registered: bool = False
    emsp_token: str | None = None
    emsp_versions_url: str | None = None
    locations: list[dict] = field(default_factory=default_locations)
    tariffs: list[dict] = field(default_factory=default_tariffs)
    tokens: dict[str, dict] = field(default_factory=dict)
    sessions: dict[str, dict] = field(default_factory=dict)
    cdrs: list[dict] = field(default_factory=list)
    _seq: itertools.count = field(default_factory=lambda: itertools.count(1))

    def reset(self) -> None:
        self.registered = False
        self.emsp_token = None
        self.emsp_versions_url = None
        self.locations = default_locations()
        self.tariffs = default_tariffs()
        self.tokens.clear()
        self.sessions.clear()
        self.cdrs.clear()

    def auth_ok(self, auth_header: str | None) -> bool:
        if not auth_header or not auth_header.startswith("Token "):
            return False
        tok = auth_header[6:].strip()
        return tok == (self.cpo_token if self.registered else self.bootstrap_token)

    def find_evse(self, location_id: str, evse_uid: str | None = None) -> tuple[dict | None, dict | None]:
        for loc in self.locations:
            if loc["id"] != location_id:
                continue
            if evse_uid is None:
                return loc, loc["evses"][0] if loc["evses"] else None
            for evse in loc["evses"]:
                if evse["uid"] == evse_uid:
                    return loc, evse
        return None, None

    def authorize_token(self, token_uid: str, *, location_id: str | None = None) -> dict:
        tok = self.tokens.get(token_uid)
        if tok and tok.get("valid") is False:
            return {"allowed": "BLOCKED", "info": {"language": "en", "text": "Token blocked"}}
        if location_id and self.find_evse(location_id)[0] is None:
            return {"allowed": "NOT_ALLOWED", "info": {"language": "en", "text": "Unknown location"}}
        return {"allowed": "ALLOWED", "authorization_reference": f"AUTH-{token_uid}"}

    def start_session(
        self,
        *,
        location_id: str,
        evse_uid: str,
        token: dict,
        authorization_reference: str | None = None,
        now: datetime | None = None,
    ) -> tuple[str, dict | None]:
        loc, evse = self.find_evse(location_id, evse_uid)
        if loc is None or evse is None:
            return "REJECTED", None
        if evse["status"] not in ("AVAILABLE", "RESERVED"):
            return "REJECTED", None

        sid = f"SES-{next(self._seq):05d}"
        ts = (now or datetime.now(UTC)).strftime("%Y-%m-%dT%H:%M:%SZ")
        evse["status"] = "CHARGING"
        evse["last_updated"] = ts
        sess = {
            "country_code": loc["country_code"],
            "party_id": loc["party_id"],
            "id": sid,
            "start_date_time": ts,
            "kwh": 0.0,
            "cdr_token": {
                "country_code": token.get("country_code", "TR"),
                "party_id": token.get("party_id", "TST"),
                "uid": token["uid"],
                "type": token.get("type", "APP_USER"),
                "contract_id": token.get("contract_id", f"TR-TST-{token['uid']}"),
            },
            "auth_method": "COMMAND",
            "authorization_reference": authorization_reference or f"AUTH-{sid}",
            "location_id": location_id,
            "evse_uid": evse_uid,
            "connector_id": evse["connectors"][0]["id"],
            "currency": "TRY",
            "status": "ACTIVE",
            "last_updated": ts,
        }
        self.sessions[sid] = sess
        return "ACCEPTED", sess

    def stop_session(
        self,
        session_id: str,
        *,
        kwh: float = 32.5,
        duration_minutes: int = 25,
        unit_price_tl: float = 8.5,
        now: datetime | None = None,
    ) -> tuple[str, dict | None]:
        sess = self.sessions.get(session_id)
        if sess is None or sess["status"] != "ACTIVE":
            return "UNKNOWN_SESSION", None

        ts = (now or datetime.now(UTC)).strftime("%Y-%m-%dT%H:%M:%SZ")
        sess["status"] = "COMPLETED"
        sess["kwh"] = round(kwh, 3)
        sess["end_date_time"] = ts
        sess["last_updated"] = ts

        _, evse = self.find_evse(sess["location_id"], sess["evse_uid"])
        if evse is not None:
            evse["status"] = "AVAILABLE"
            evse["last_updated"] = ts

        energy_cost = round(kwh * unit_price_tl, 2)
        cdr = {
            "country_code": sess["country_code"],
            "party_id": sess["party_id"],
            "id": f"CDR-{session_id}",
            "start_date_time": sess["start_date_time"],
            "end_date_time": ts,
            "session_id": session_id,
            "cdr_token": sess["cdr_token"],
            "auth_method": sess["auth_method"],
            "authorization_reference": sess["authorization_reference"],
            "cdr_location": {
                "id": sess["location_id"],
                "evse_uid": sess["evse_uid"],
                "connector_id": sess["connector_id"],
            },
            "currency": "TRY",
            "charging_periods": [
                {
                    "start_date_time": sess["start_date_time"],
                    "dimensions": [
                        {"type": "ENERGY", "volume": round(kwh, 3)},
                        {"type": "TIME", "volume": float(duration_minutes * 60)},
                    ],
                }
            ],
            "total_cost": {"excl_vat": energy_cost, "incl_vat": round(energy_cost * 1.20, 2)},
            "total_energy": round(kwh, 3),
            "total_time": round(duration_minutes / 60.0, 4),
            "last_updated": ts,
        }
        self.cdrs.append(cdr)
        return "ACCEPTED", cdr
