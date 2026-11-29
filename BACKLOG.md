# EV_PNC_simulator — TOGAF ADM & SDLC Backlog

## Completed (Wave 1)
- [x] **SIM-01 (`H-03`)**: Contract-driven Hubject OICP 2.3 & OPCP 1.0 mock hub with schema validation, webhooks, and failure-injection rules.
- [x] **SIM-02 (`H-04`)**: Contract-driven GIREVE OCPI 2.2.1 IOP & PNCP 1.2.0 webhook mock hub with eMSP driver and fixed wall-clock range test.
- [x] **SIM-03 (`P1-04`, `cpo/`)**: OCPI 2.2.1 CPO simulator covering credentials, locations, tariffs, token authorization, session start/stop, CDR generation, and `/_mock/rules` fault injection.
- [x] **SIM-04 (`CP-PNC-001`, `CP-PNC-002`, `iso15118/`)**: ISO 15118 EV/SECC Plug&Charge handshake simulator with cert chain/CRL check and app/guest fallback options.
- [x] **SIM-05 (`replay/`)**: Multi-stop İstanbul–Ankara corridor trip replay with failure-injection scenarios and reroute verification.

## Next Waves (Wave 2–3)
- [ ] **SIM-06 (`X-07`)**: Add Kafka redelivery/failure kit (duplicate, reorder, poison message, slow consumer) and header-printing debug consumer after `X-02`/`X-03`.
- [ ] **SIM-07 (`P1-05`)**: Wire `EV_PNC_simulator` container into the E2E Testcontainers harness alongside `EV_PNC_hub-gateway` and `EV_PNC_ocpi-emsp`.
