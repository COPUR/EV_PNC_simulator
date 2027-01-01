@PLT-36 @UC-PLT-37 @PLT-FS-07 @PLT-F45 @UC-PLT-BACKLOG @PLT-FS-BACKLOG @PLT-F-36
Feature: PO-Readable End-to-End Acceptance Test Harness
  As a Product Owner and QA engineer
  I want PO-readable Gherkin acceptance scenarios executed directly against the EV PnC simulator on every merge to main with a monotonic regression ratchet
  So that every verified end-to-end journey stays green forever and regressions fail CI immediately

  @ACC-01 @happy @ocpi-cpo
  Scenario: OCPI 2.2.1 CPO happy-path charging session produces a completed session and CDR
    Given a fresh OCPI 2.2.1 CPO simulator
    When the eMSP discovers OCPI version "2.2.1" and registers credentials
    And the eMSP queries locations and tariffs
    And the eMSP authorizes token "TOK-ACC-01" at location "LOC-BOLU-01"
    And the eMSP starts a session at location "LOC-BOLU-01" EVSE "TR*ZES*E30001"
    And the eMSP stops the active session with 38.5 kWh over 20 minutes
    Then the last command result is "ACCEPTED"
    And the CPO records 1 completed sessions and 1 CDRs

  @ACC-02 @negative @rejected-start
  Scenario: Rejected session start leaves zero sessions and zero CDRs
    Given a fresh OCPI 2.2.1 CPO simulator
    When the eMSP discovers OCPI version "2.2.1" and registers credentials
    And fault injection rejects the next START_SESSION command
    And the eMSP starts a session at location "LOC-BOLU-01" EVSE "TR*ZES*E30001"
    Then the last command result is "REJECTED"
    And the CPO records 0 completed sessions and 0 CDRs

  @ACC-03 @corridor @iso15118
  Scenario: Istanbul-Ankara corridor trip completes with Plug&Charge authentication
    Given a default corridor EV with a valid GIREVE Plug&Charge certificate
    When the Istanbul-Ankara corridor trip replay executes with no faults
    Then the corridor trip completes with at least 1 Plug&Charge successes

  @ACC-04 @resilience @fallback
  Scenario: Revoked Plug&Charge certificate falls back cleanly on the Istanbul-Ankara corridor
    Given a default corridor EV with a valid GIREVE Plug&Charge certificate
    When the Istanbul-Ankara corridor trip replay executes with fault "pnc_cert_revoked" on EVSE "TR*ESR*E30003"
    Then the corridor trip completes with at least 1 Plug&Charge fallbacks
