@PLT-45 @P2-10 @UC-PLT-56 @PLT-FS-06 @PLT-F78 @UC-PLT-BACKLOG @PLT-FS-BACKLOG @PLT-F-45
Feature: ISO 15118 EVCC and SECC Plug&Charge Simulation (P2-10)
  In order to verify Plug&Charge end-to-end from EV contract certificate authentication to billing settlement without physical hardware
  As the PLT Platform QA owner
  I want an open-source Go ISO 15118 EVCC and SECC simulator running over a real X.509 test PKI that ends in an OCPI 2.2.1 session and CDR

  Background:
    Given an ephemeral X.509 ECDSA P-256 test PKI with V2G Root CA, MO Sub-CA, SECC server certificate, and EVCC contract certificate
    And the workflow verification pattern "/plt/iso15118-simulation/evpnc-platform-infra/mvp-1/evcc-secc-session-sim/v01/run-iso15118-sim"

  @happy @iso15118 @test-pki @ocpi-cdr
  Scenario: Open-source EVCC and SECC complete a TLS 1.3 mTLS Plug&Charge session against the test PKI and emit an OCPI session and CDR
    When the EVCC connects to the SECC over TLS 1.3 mutual TLS using its MO-signed contract certificate for EMAID "TR-TST-C00000045-1"
    Then the SECC validates the X.509 contract chain against the test PKI and completes SessionSetup, ServiceDiscovery, PaymentServiceSelection, ContractAuthentication, PowerDelivery, and SessionStop
    And the simulation ends in a COMPLETED OCPI 2.2.1 Session and a matching OCPI 2.2.1 CDR with positive energy and total cost

  @negative @fail-closed @test-pki
  Scenario: Untrusted CA, expired certificate, revoked serial, or invalid charging parameters fail closed with zero OCPI session or CDR
    Given an EVCC presenting a rogue-CA certificate, an expired certificate, or a CRL-revoked serial number
    When the EVCC attempts an ISO 15118 Plug&Charge session against the SECC
    Then the session fails closed with an explicit error and emits neither an OCPI Session nor an OCPI CDR

  @idempotency
  Scenario: Re-running the ISO 15118 simulation with the same session ID is deterministic and does not duplicate OCPI CDRs
    When the EVCC and SECC run twice with the same deterministic session ID and clock against an OCPI receiver
    Then the generated OCPI Session and CDR identifiers match and no duplicate CDR is recorded
