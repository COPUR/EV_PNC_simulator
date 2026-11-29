# EV_PNC_simulator

Contract-driven roaming hub mocks (Hubject OICP 2.3 / OPCP 1.0, GIREVE OCPI 2.2.1 / PNCP 1.2.0), OCPI 2.2.1 CPO simulator, ISO 15118 EV/SECC Plug&Charge handshake simulator, and multi-stop İstanbul–Ankara corridor trip replay with failure injection.

**Runtime:** Python >= 3.11 (Starlette, Uvicorn, JSON Schema, PyYAML, HTTPX), managed with `uv`.

## Simulator Modules

| Package | Purpose | Card / Spec |
|---|---|---|
| `ev_pnc_simulator.hubject` | Hubject OICP 2.3 & OPCP 1.0 mock server, webhooks, AUP enforcement, failure injection | `H-03`, `T-HUBJECT-33` |
| `ev_pnc_simulator.gireve` | GIREVE OCPI 2.2.1 IOP & PNCP 1.2.0 webhook mock server and eMSP driver | `H-04` |
| `ev_pnc_simulator.cpo` | OCPI 2.2.1 CPO simulator (credentials, locations, tariffs, token authorize, `START_SESSION`/`STOP_SESSION`, sessions, CDRs, `/_mock/rules`) | `P1-04`, `P1-05` |
| `ev_pnc_simulator.iso15118` | ISO 15118-2/20 EV ↔ SECC Plug&Charge handshake with certificate chain/CRL verification and `app_start`/`guest_start` fallback | `CP-PNC-001`, `CP-PNC-002` |
| `ev_pnc_simulator.replay` | Multi-stop İstanbul–Ankara O-4 corridor trip replay exercising PnC, CPO sessions, and fault injection (`evse_out_of_order`, `pnc_pool_unreachable`, `pnc_cert_revoked`, `cpo_command_rejected`) | `X-07` |

## Quickstart

```bash
# Point at a local EV_PNC_hub-contracts checkout (or run `make contracts`)
EV_PNC_CONTRACTS_DIR=../EV_PNC_hub-contracts uv run --extra test pytest -q

# Run individual simulators
uv run python -m ev_pnc_simulator.hubject --host 127.0.0.1 --port 8080
uv run python -m ev_pnc_simulator.gireve --host 127.0.0.1 --port 8081 --public-url http://localhost:8081
uv run python -m ev_pnc_simulator.cpo --host 127.0.0.1 --port 8082
```

## Container Image

The `Dockerfile` uses pinned `python:3.13-slim` and runs as non-root `USER sim` (`uid 10001`).

## Governance & CI

- Apache-2.0 licensed (`LICENSE`); contract sources are pinned in `contracts.lock` (never vendored).
- CI enforces `ruff`, `pytest`, container build & smoke tests, `gitleaks`, `audit.py`, and AI PR review (`review / verdict`).
