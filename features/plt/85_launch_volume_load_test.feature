@PLT-52 @P6-01 @UC-PLT-15 @PLT-FS-06 @PLT-F85 @UC-PLT-BACKLOG @PLT-FS-BACKLOG @PLT-F-52
Feature: Launch-Volume Load Test in Simulator (P6-01)
  In order to confirm the EV PnC platform meets launch-volume session throughput and P99 latency SLOs before public launch
  As the PLT Platform QA owner
  I want a reproducible simulator load test driving target business-model sessions per second, asserting P99 latency within SLO, and verifying every bottleneck is fixed or carded

  Background:
    Given the launch-volume profile and bottleneck register at "load/p6-01-launch-volume-profile.json"
    And the workflow verification pattern "/plt/baseline-load-sizing/evpnc-platform-infra/mvp-1/launch-volume-load-test/v01/run-launch-load-test"

  @happy @launch-volume @p99-slo
  Scenario: Launch-volume simulator load test achieves target sessions per second within P99 SLO
    When "RunLaunchLoadTest" drives concurrent charging start/stop sessions against the simulator HTTP handler at the business-model target rate
    Then achieved sessions per second meets or exceeds the business-model target
    And measured P99 latency is within the configured SLO budget with error rate at or below 0.1 percent

  @happy @bottlenecks
  Scenario: Every identified bottleneck in the launch-volume profile is either fixed or carded
    When "ValidateProfile" inspects "load/p6-01-launch-volume-profile.json"
    Then every bottleneck entry is marked "fixed" or "carded" with an explicit resolution reference or card ID

  @negative @fail-closed
  Scenario: Missed throughput target, P99 SLO breach, high error rate, or uncarded open bottleneck fails closed
    Given a slow target handler breaching the P99 SLO, an erroring handler exceeding error budget, or a profile containing an open uncarded bottleneck
    When "RunLaunchLoadTest" or "ValidateProfile" executes
    Then it fails closed with an explicit error and zero false pass

  @idempotency
  Scenario: Re-running profile validation and bounded launch-volume load tests is repeatable and side-effect free
    When "ValidateProfile" and "RunLaunchLoadTest" run twice on identical inputs
    Then both runs pass SLO checks without mutating profile files or leaking server resources
