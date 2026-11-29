"""ASGI Starlette app for the OCPI 2.2.1 CPO simulator."""

from __future__ import annotations

from starlette.applications import Starlette
from starlette.requests import Request
from starlette.responses import JSONResponse, Response
from starlette.routing import Route

from ..mockcore import Mock, admin_routes
from ..ocpi import envelope, error_for, paginate, window
from .sim import VERSION, CpoSimulator


def create_app(*, base_url: str = "http://testserver") -> Starlette:
    mock = Mock("cpo")
    cpo = CpoSimulator(mock=mock, base_url=base_url)
    v = f"/ocpi/{VERSION}"

    def _op_wrap(operation: str, handler, *, protected: bool = True):
        async def endpoint(request: Request) -> Response:
            body = None
            if request.method in ("POST", "PUT", "PATCH"):
                raw = await request.body()
                if raw:
                    try:
                        body = await request.json()
                    except ValueError:
                        body = None
            rule = mock.rules.take({operation}, body, request.path_params)
            entry = mock.record(request, operation, request.path_params, body, rule)
            if protected and not cpo.auth_ok(request.headers.get("authorization")):
                return mock.finish(entry, error_for(request, 2001, "unauthorized token", http=401))
            pre = await mock.pre_response(rule)
            if pre is not None:
                return mock.finish(entry, pre)
            if rule and "ocpi_status" in rule.do:
                return mock.finish(
                    entry,
                    error_for(request, int(rule.do["ocpi_status"]), rule.do.get("message", "injected ocpi error")),
                )
            resp = await handler(request, body, rule)
            return mock.finish(entry, resp)

        return endpoint

    async def versions(request: Request, _body, _rule) -> Response:
        return JSONResponse(envelope([{"version": VERSION, "url": f"{cpo.base_url}{v}"}]))

    async def version_details(request: Request, _body, _rule) -> Response:
        eps = [
            {"identifier": mod, "role": "SENDER", "url": f"{cpo.base_url}{v}/{mod}"}
            for mod in ("credentials", "locations", "tariffs", "sessions", "cdrs", "tokens", "commands")
        ]
        return JSONResponse(envelope({"version": VERSION, "endpoints": eps}))

    async def credentials(request: Request, body, _rule) -> Response:
        if request.method == "GET":
            return JSONResponse(
                envelope(
                    {
                        "token": cpo.cpo_token if cpo.registered else cpo.bootstrap_token,
                        "url": f"{cpo.base_url}/ocpi/versions",
                        "roles": [{"role": "CPO", "party_id": cpo.party_id, "country_code": cpo.country_code}],
                    }
                )
            )
        if request.method == "DELETE":
            cpo.registered = False
            cpo.emsp_token = None
            return JSONResponse(envelope({}))
        if not isinstance(body, dict) or not body.get("token") or not body.get("url"):
            return error_for(request, 2001, "token and url are required")
        cpo.emsp_token = body["token"]
        cpo.emsp_versions_url = body["url"]
        cpo.registered = True
        return JSONResponse(
            envelope(
                {
                    "token": cpo.cpo_token,
                    "url": f"{cpo.base_url}/ocpi/versions",
                    "roles": [{"role": "CPO", "party_id": cpo.party_id, "country_code": cpo.country_code}],
                }
            ),
            status_code=201 if request.method == "POST" else 200,
        )

    async def locations_get(request: Request, _body, _rule) -> Response:
        rows, err = window(request, cpo.locations, max_range=None)
        if err:
            return error_for(request, 2001, err)
        chunk, headers = paginate(request, rows, max_limit=100)
        return JSONResponse(envelope(chunk), headers=headers)

    async def tariffs_get(request: Request, _body, _rule) -> Response:
        rows, err = window(request, cpo.tariffs, max_range=None)
        if err:
            return error_for(request, 2001, err)
        chunk, headers = paginate(request, rows, max_limit=100)
        return JSONResponse(envelope(chunk), headers=headers)

    async def sessions_get(request: Request, _body, _rule) -> Response:
        rows, err = window(request, list(cpo.sessions.values()), max_range=None)
        if err:
            return error_for(request, 2001, err)
        chunk, headers = paginate(request, rows, max_limit=100)
        return JSONResponse(envelope(chunk), headers=headers)

    async def cdrs_get(request: Request, _body, _rule) -> Response:
        rows, err = window(request, cpo.cdrs, max_range=None)
        if err:
            return error_for(request, 2001, err)
        chunk, headers = paginate(request, rows, max_limit=100)
        return JSONResponse(envelope(chunk), headers=headers)

    async def token_authorize(request: Request, body, _rule) -> Response:
        uid = request.path_params["token_uid"]
        loc_id = (body or {}).get("location_id") if isinstance(body, dict) else None
        return JSONResponse(envelope(cpo.authorize_token(uid, location_id=loc_id)))

    async def command(request: Request, body, rule) -> Response:
        cmd = request.path_params["command"]
        if not isinstance(body, dict):
            return error_for(request, 2001, "missing command payload")
        if rule and "command_result" in rule.do:
            return JSONResponse(envelope({"result": rule.do["command_result"], "timeout": 30}))
        if cmd == "START_SESSION":
            tok = body.get("token")
            loc_id = body.get("location_id")
            evse_uid = body.get("evse_uid")
            if not isinstance(tok, dict) or not loc_id or not evse_uid:
                return error_for(request, 2001, "token, location_id, and evse_uid are required")
            res, sess = cpo.start_session(
                location_id=loc_id,
                evse_uid=evse_uid,
                token=tok,
                authorization_reference=body.get("authorization_reference"),
            )
            return JSONResponse(envelope({"result": res, "timeout": 30, "session_id": sess["id"] if sess else None}))
        if cmd == "STOP_SESSION":
            sid = body.get("session_id")
            if not sid:
                return error_for(request, 2001, "session_id is required")
            res, cdr = cpo.stop_session(
                sid,
                kwh=float(body.get("kwh", 32.5)),
                duration_minutes=int(body.get("duration_minutes", 25)),
            )
            return JSONResponse(envelope({"result": res, "timeout": 30, "cdr_id": cdr["id"] if cdr else None}))
        return error_for(request, 2001, f"unsupported command {cmd}")

    served = [
        ("versions", "/ocpi/versions", ["GET"], False, versions),
        ("version-details", v, ["GET"], True, version_details),
        ("credentials", f"{v}/credentials", ["GET", "POST", "PUT", "DELETE"], True, credentials),
        ("locations-get", f"{v}/locations", ["GET"], True, locations_get),
        ("tariffs-get", f"{v}/tariffs", ["GET"], True, tariffs_get),
        ("sessions-get", f"{v}/sessions", ["GET"], True, sessions_get),
        ("cdrs-get", f"{v}/cdrs", ["GET"], True, cdrs_get),
        ("token-authorize", f"{v}/tokens/{{country_code}}/{{party_id}}/{{token_uid}}/authorize", ["POST"], True, token_authorize),
        ("command", f"{v}/commands/{{command}}", ["POST"], True, command),
    ]

    routes = [Route(path, _op_wrap(op, h, protected=prot), methods=methods) for op, path, methods, prot, h in served]
    routes.extend(
        admin_routes(
            mock,
            known_operations=lambda: {op for op, *_ in served},
            describe=lambda: {
                "ocpi_version": VERSION,
                "registered": cpo.registered,
                "locations": len(cpo.locations),
                "sessions": len(cpo.sessions),
                "cdrs": len(cpo.cdrs),
            },
            reset=cpo.reset,
        )
    )
    app = Starlette(routes=routes)
    app.state.cpo = cpo
    app.state.mock = mock
    return app
