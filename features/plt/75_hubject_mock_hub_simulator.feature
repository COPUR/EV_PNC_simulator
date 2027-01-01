@PLT-42 @H-03 @UC-PLT-55 @PLT-FS-06 @PLT-F75 @UC-PLT-BACKLOG @PLT-FS-BACKLOG @PLT-F-42
Feature: Hubject Mock Hub from Pinned Contract with Failure Injection (H-03)
  In order to verify eMSP roaming integrations against Hubject OICP 2.3 and OPCP 1.0 without hitting live roaming hubs
  As the PLT Platform QA owner
  I want a contract-driven Hubject mock hub serving every EMP operation and injecting every OICP StatusCode and OPCP error

  Background:
    Given the pinned Hubject contracts declared in "contracts.lock"
    And the workflow verification pattern "/plt/roaming-hub-simulators/evpnc-platform-infra/mvp-1/hubject-mock-hub/v01/run-hubject-mock"

  @happy @T-HUBJECT-03
  Scenario: Mock serves every pinned OICP 2.3 EMP and OPCP 1.0 operation with schema-valid responses
    When "T-HUBJECT-03" exercises all 14 OICP EMP operations (9 served and 5 driven) and all 22 OPCP 1.0 operations
    Then every served OICP operation returns a response valid against the pinned OpenAPI schema
    And every driven OICP operation validates both outbound request and eMSP response schemas
    And OPCP endpoints enforce bearer authentication, stateful webhook CRUD, signed event delivery, and AUP rate limits when enabled

  @happy @T-HUBJECT-33 @status-codes
  Scenario: Every OICP StatusCode can be injected across every served EMP operation with path and body predicates
    When "T-HUBJECT-33" injects each of the 31 pinned OICP StatusCodes across all 9 served EMP operations
    Then every injected response returns HTTP 200 with the exact contract StatusCode and Description
    And failure rules matching "path.<param>" and dotted body fields trigger only on matching requests

  @happy @T-HUBJECT-33 @opcp-errors
  Scenario: Every declared OPCP error, rate limit, and latency fault can be injected
    When "T-HUBJECT-33" injects every declared HTTP error across all 22 OPCP operations including EST 5XX (500, 502, 503), rate_limit (429), and delay_ms
    Then each OPCP operation returns the injected status code, errorMessages, traceId, or Retry-After header as configured

  @negative @fail-closed
  Scenario: Unknown OICP StatusCode, OPCP status_code misuse, malformed payloads, and invalid webhook requests fail closed
    Given a failure injection rule with an unknown OICP StatusCode or an invalid request payload
    When the Hubject mock handles the request
    Then it fails closed with an explicit 4xx error and leaves mock sessions and EVSE state uncorrupted

  @idempotency
  Scenario: Resetting the Hubject mock restores clean state for repeatable T-HUBJECT-03 and T-HUBJECT-33 runs
    When "POST /_mock/reset" is invoked after mutating rules, sessions, EVSEs, and webhooks
    Then rules, sessions, and request logs are cleared and re-running the same EMP operation yields identical results
