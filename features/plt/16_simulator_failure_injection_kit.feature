@PLT-4 @X-07 @UC-PLT-14 @PLT-FS-06 @PLT-F16 @UC-PLT-BACKLOG @PLT-FS-BACKLOG @PLT-F-4
Feature: Simulator Redelivery and Consumer Failure Injection Kit
  As a QA and platform engineer validating Kafka event consumers
  I want a reusable failure-injection kit that drills duplicate, reordered, crash-before-commit, poison-message, slow-consumer, and stopped-Kafka scenarios in every consumer's CI
  So that consumers stay idempotent, dead-letter poison messages with diagnostic headers, and keep Plug&Charge authorization available from the local read model during Kafka outages

  Background:
    Given the failure injection kit runs under workflow trace "/plt/simulator-failure-kit/evpnc-platform-infra/mvp-1/consumer-redelivery-drills/v01/run-failure-kit"

  @happy @drills
  Scenario: Consumer passes duplicate, reorder, crash-before-commit, poison-message, and slow-consumer drills
    Given a Plug&Charge authorize consumer backed by a local read model
    When the failure injection kit runs all five drills (duplicate, reorder, crash_before_commit, poison_message, slow_consumer)
    Then duplicate events produce zero duplicate state mutations
    And out-of-order stale events never overwrite newer sequence versions
    And crash-before-commit redelivery recovers cleanly without double-applying state
    And poison messages route to the dead-letter queue without blocking subsequent healthy events
    And slow-consumer lag is detected within the bounded poll timeout

  @dlq-debug
  Scenario: Debug consumer prints headers and explicit dead-letter reason with secrets redacted
    Given a poison message routed to the dead-letter queue with correlation and authorization headers
    When the debug DLQ consumer drains and prints the dead-letter queue
    Then the output prints the dead-letter reason and message headers while redacting sensitive header values

  @stopped-kafka
  Scenario: Stopped-Kafka outage still allows Plug&Charge authorize from the local read model
    Given a Plug&Charge contract has been projected into the local read model
    When the simulated Kafka broker is stopped
    Then broker polling fails with a stopped-broker error
    And Plug&Charge authorize still answers "ALLOWED" for active contracts and "BLOCKED" for revoked contracts from the local read model

  @negative @fail-closed @idempotency
  Scenario: Invalid drill configuration fails closed and repeated runs are idempotent
    Given an unknown drill name, nil consumer, or non-positive timeout
    When the failure injection kit validates the run request
    Then it fails closed with an explicit error and zero partial state
    And running the valid drill suite twice yields identical passing reports
