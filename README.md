# EV_PNC_simulator

Contract-driven EV Plug&Charge and e-mobility roaming simulator in **Go 1.27** (standard library + `gopkg.in/yaml.v3`).
Aligned with **TOGAF ADM** (ADR-0021 Zero-Python enterprise stack standardization) — zero Python runtime dependencies.

## Simulated Components

- **Hubject OICP 2.3 + OPCP 1.0 Mock (`--hubject`)**: 14 OICP operations (served + driven), 22 OPCP operations, status codes parsed from pinned OpenAPI, AUP rate limiting, signed OPCP webhooks.
- **GIREVE OCPI 2.2.1 IOP + PNCP Mock (`--gireve`)**: Base64 token auth, registration handshake, paging (`Link` / `X-Total-Count`), `START_SESSION` / `STOP_SESSION` async callbacks, `payload-signature` PNCP HMAC verification.
- **OCPI 2.2.1 CPO Simulator (`--cpo`)**: Credentials handshake, locations, token authorization, session/CDR lifecycle, `/_mock/rules` fault injection.
- **ISO 15118-2 / 15118-20 Handshake & Corridor Trip Replay (`internal/iso15118`, `internal/replay`)**: Contract certificate / CRL pool validation, fallback classification, multi-stop Istanbul–Ankara replay.

## Owning Squad

- **Owner:** `platform squad` (`PLT`, `UC-PLT-17` / `PLT-FS-07` / `PLT-F20`)

## How to Run

```bash
make serve-hubject   # http://127.0.0.1:8080
make serve-gireve    # http://127.0.0.1:8081
make serve-cpo       # http://127.0.0.1:8082
```

## How to Test

```bash
make contracts
make lint
make test
bash scripts/smoke-test.sh
```
