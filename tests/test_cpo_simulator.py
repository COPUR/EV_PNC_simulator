"""Tests for the OCPI 2.2.1 CPO simulator."""

from __future__ import annotations

from starlette.testclient import TestClient

from ev_pnc_simulator.cpo import create_app


def _register(client: TestClient) -> dict[str, str]:
    boot = {"Authorization": "Token CPO-TOKEN-A"}
    r = client.post(
        "/ocpi/2.2.1/credentials",
        headers=boot,
        json={
            "token": "EMSP-TOKEN-1",
            "url": "http://emsp/ocpi/versions",
            "roles": [{"role": "EMSP", "party_id": "TST", "country_code": "TR"}],
        },
    )
    assert r.status_code == 201
    cpo_tok = r.json()["data"]["token"]
    return {"Authorization": f"Token {cpo_tok}"}


def test_cpo_credentials_locations_session_and_cdr_flow():
    app = create_app()
    with TestClient(app) as c:
        assert c.get("/ocpi/versions").json()["data"][0]["version"] == "2.2.1"
        assert c.get("/ocpi/2.2.1/locations").status_code == 401

        h = _register(c)
        locs = c.get("/ocpi/2.2.1/locations", headers=h).json()["data"]
        assert len(locs) == 2

        auth = c.post(
            "/ocpi/2.2.1/tokens/TR/TST/TOK-1/authorize",
            headers=h,
            json={"location_id": "LOC-BOLU-01"},
        ).json()["data"]
        assert auth["allowed"] == "ALLOWED"

        start = c.post(
            "/ocpi/2.2.1/commands/START_SESSION",
            headers=h,
            json={
                "location_id": "LOC-BOLU-01",
                "evse_uid": "TR*ZES*E30001",
                "token": {"uid": "TOK-1", "type": "APP_USER"},
            },
        ).json()["data"]
        assert start["result"] == "ACCEPTED"
        sid = start["session_id"]

        stop = c.post(
            "/ocpi/2.2.1/commands/STOP_SESSION",
            headers=h,
            json={"session_id": sid, "kwh": 40.0, "duration_minutes": 20},
        ).json()["data"]
        assert stop["result"] == "ACCEPTED"

        sessions = c.get("/ocpi/2.2.1/sessions", headers=h).json()["data"]
        cdrs = c.get("/ocpi/2.2.1/cdrs", headers=h).json()["data"]
        assert len(sessions) == 1 and sessions[0]["status"] == "COMPLETED"
        assert len(cdrs) == 1 and cdrs[0]["total_energy"] == 40.0


def test_cpo_failure_injection_rules():
    app = create_app()
    with TestClient(app) as c:
        h = _register(c)
        r = c.post(
            "/_mock/rules",
            json={"operation": "command", "when": {}, "do": {"command_result": "REJECTED"}, "times": 1},
        )
        assert r.status_code == 201
        res = c.post(
            "/ocpi/2.2.1/commands/START_SESSION",
            headers=h,
            json={"location_id": "LOC-BOLU-01", "evse_uid": "TR*ZES*E30001", "token": {"uid": "T1"}},
        ).json()["data"]
        assert res["result"] == "REJECTED"

        c.post("/_mock/rules", json={"operation": "tariffs-get", "when": {}, "do": {"http_status": 503}, "times": 1})
        assert c.get("/ocpi/2.2.1/tariffs", headers=h).status_code == 503
