@PLT-35 @UC-PLT-36 @PLT-FS-06 @PLT-F44 @UC-PLT-BACKLOG @PLT-FS-BACKLOG @PLT-F-35
Feature: Containerized OCPI 2.2.1 CPO Simulator for CI
  As a QA and platform engineer validating EV PnC eMSP integrations
  I want an OCPI 2.2.1 CPO simulator supporting all core modules and scripted CI scenarios
  So that happy-path, rejected-start, and late-CDR flows run deterministically in CI containers

  Background:
    Given the OCPI 2.2.1 CPO simulator is running with default corridor locations and tariffs
    And the workflow trace pattern is "/plt/ocpi-cpo-simulator/evpnc-platform-infra/mvp-1/ocpi-221-ci-simulator/v01/run-cpo-simulator"

  @happy
  Scenario: Happy-path OCPI 2.2.1 CPO lifecycle completes with immediate CDR
    Given an eMSP client discovers OCPI version "2.2.1" and completes the credentials handshake
    When the eMSP queries locations and tariffs, authorizes a token, starts a session, and stops the session
    Then the START_SESSION and STOP_SESSION commands return "ACCEPTED"
    And the session status transitions to "COMPLETED"
    And a matching CDR is immediately available from the CDRs endpoint

  @rejected-start
  Scenario: Scripted rejected-start scenario refuses session start without mutating state
    Given a registered eMSP client runs the "rejected_start" scripted scenario
    When START_SESSION is rejected by fault injection
    Then the command result is "REJECTED"
    And zero sessions and zero CDRs are created

  @late-cdr @idempotency
  Scenario: Scripted late-CDR scenario defers CDR emission and flushes idempotently
    Given a registered eMSP client runs the "late_cdr" scripted scenario
    When STOP_SESSION completes the session while CDR emission is delayed
    Then the session status is "COMPLETED" and the CDRs endpoint initially returns 0 CDRs
    When the late-CDR delay elapses or the pending CDRs are flushed
    Then exactly 1 matching CDR appears from the CDRs endpoint
    And flushing pending CDRs again does not duplicate the CDR

  @negative
  Scenario: Invalid scenario name or unauthorized request fails closed
    Given an unknown scenario name or missing OCPI Token header is submitted
    When the CPO simulator validates the request
    Then the request is rejected with an explicit error and no partial state is written

  @ci-container
  Scenario: Simulator CLI binary runs in server mode and CI scripted scenario mode
    Given the ev-pnc-simulator binary is built from cmd/ev-pnc-simulator
    When invoked in CPO server mode or with "--cpo --scenario all"
    Then the server exposes "/_mock/health" and scripted scenarios pass with structured JSON output
