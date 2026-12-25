@PLT-51 @UC-PLT-55 @PLT-FS-06 @PLT-F84
Feature: ECHX Mock Hub Simulator with Failure Injection
  As a roaming gateway engineer
  I want an ECHX OCPI mock hub simulator supporting paginated responses with Link headers, "-" fields, and failure injection
  So that T-EC-09 pagination and T-EC-15 resilience scenarios are verified deterministically.

  Scenario: Paginated locations response with Link headers and "-" placeholder fields (T-EC-09)
    Given the ECHX mock hub is seeded with 5 locations and page limit 2
    When the client fetches pages starting at offset 0
    Then page 1 returns 2 items, X-Total-Count 5, a Link header pointing to offset 2, and "-" placeholder fields preserved
    And following Link headers retrieves all 5 locations cleanly with no Link header on the final page

  Scenario: Failure injection returns 5xx HTTP error (T-EC-15)
    Given the ECHX mock hub has 5xx failure injection configured with status 503
    When the client requests /ocpi/2.2.1/locations
    Then the mock responds with HTTP 503 Service Unavailable

  Scenario: Failure injection simulates request timeout (T-EC-15)
    Given the ECHX mock hub has timeout failure injection configured
    When the client requests /ocpi/2.2.1/locations with a short timeout
    Then the request exceeds the client deadline and fails with timeout

  Scenario: Failure injection serves partial page and empty Link header (T-EC-15)
    Given the ECHX mock hub has partial-page or empty-link failure injection configured
    When the client requests page 1 of /ocpi/2.2.1/locations
    Then partial-page truncates the response items and empty-link emits an empty Link header
