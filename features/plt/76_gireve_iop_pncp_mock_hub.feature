@PLT-43 @H-04 @UC-PLT-55 @PLT-FS-06 @PLT-F76 @UC-PLT-BACKLOG @PLT-FS-BACKLOG @PLT-F-43
Feature: GIREVE IOP and PNCP Mock Hub Simulator (H-04)
  In order to verify eMSP roaming integration with GIREVE OCPI 2.2.1 IOP and PNCP webhooks without hitting live hubs
  As the PLT Platform QA owner
  I want a contract-driven GIREVE mock hub supporting registration, tokens, commands, failure injection, and HMAC-signed PNCP webhooks

  Background:
    Given the pinned GIREVE profiles declared in "contracts.lock"
    And the workflow verification pattern "/plt/roaming-hub-simulators/evpnc-platform-infra/mvp-1/gireve-mock-hub/v01/run-gireve-mock"

  @happy @T-GIREVE-03
  Scenario: Registration, tokens, commands, and driven IOP operations pass on the GIREVE mock
    When "T-GIREVE-03" runs IOP registration, Base64 token auth, locations/tariffs pulls, RFID token PUT, START_SESSION/STOP_SESSION commands with CommandResult callback delivery, and driven IOP pushes
    Then registration exchanges Base64-encoded tokens and advertises only GIREVE-supported OCPI 2.2.1 modules
    And RFID tokens return 201 on create and 200 on replace while eMAID pushes are refused
    And START_SESSION and STOP_SESSION return ACCEPTED and deliver CommandResult callbacks with OCPI routing and tracing headers

  @happy @pncp-hmac
  Scenario: PNCP webhooks are signed with Base64 HMAC-SHA256 in payload-signature and support fault injection
    When "POST /_mock/pncp/emit" delivers a pinned PNCP event with a shared secret
    Then the outbound request carries a valid Base64 HMAC-SHA256 "payload-signature" header verified by "VerifyPNCPRequest"
    And setting "corrupt_signature" to true produces a signature rejected by "VerifyPNCPRequest"
    And failure-injection rules targeting "pncp-webhook" intercept webhook emission deterministically

  @negative @fail-closed
  Scenario: Invalid tokens, unknown commands, invalid CommandResult overrides, missing routing headers, and unknown PNCP events fail closed
    Given invalid OCPI headers, an unpushed token, an unsupported command result override, or an unknown PNCP event type
    When the GIREVE mock processes the request
    Then it fails closed with the appropriate OCPI status code or HTTP 4xx error without corrupting hub state

  @idempotency
  Scenario: Unregistering or resetting the GIREVE mock restores clean state for repeatable T-GIREVE-03 runs
    When "POST /_mock/drive/unregister" or "POST /_mock/reset" is invoked and registration runs again
    Then stale tokens, sessions, commands, and rules are cleared and subsequent T-GIREVE-03 runs succeed identically
