Feature: POST /experiments

  Background:
    * url baseUrl

  Scenario: create a pending experiment
    * def UUID = Java.type('java.util.UUID')
    * def suffix = UUID.randomUUID().toString()
    * def experimentName = 'karate-' + suffix.substring(0, 8)
    * def idempotencyKey = 'karate-' + suffix
    * def payload = read('classpath:experiments/payloads/pod-delete.json')
    * payload.name = experimentName

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And header Idempotency-Key = idempotencyKey
    And request payload
    When method post
    Then status 202
    And match header Content-Type == 'application/json'
    And match response == { id: '#string', status: 'PENDING', created_at: '#string' }
    And match response.id == '#regex ^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
    * assert Java.type('java.time.Instant').parse(response.created_at) != null
    * assert (responseHeaders['Idempotent-Replayed'] || responseHeaders['idempotent-replayed']) == null

  Scenario: replay an identical request
    * def UUID = Java.type('java.util.UUID')
    * def suffix = UUID.randomUUID().toString()
    * def experimentName = 'karate-' + suffix.substring(0, 8)
    * def idempotencyKey = 'karate-' + suffix
    * def payload = read('classpath:experiments/payloads/pod-delete.json')
    * payload.name = experimentName

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And header Idempotency-Key = idempotencyKey
    And request payload
    When method post
    Then status 202
    * def original = response

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And header Idempotency-Key = idempotencyKey
    And request payload
    When method post
    Then status 202
    And match response == original
    * def replayHeader = responseHeaders['Idempotent-Replayed'] || responseHeaders['idempotent-replayed']
    * assert replayHeader != null && replayHeader[0] == 'true'

  Scenario: reject reuse of an idempotency key with a different payload
    * def UUID = Java.type('java.util.UUID')
    * def suffix = UUID.randomUUID().toString()
    * def experimentName = 'karate-' + suffix.substring(0, 8)
    * def idempotencyKey = 'karate-' + suffix
    * def payload = read('classpath:experiments/payloads/pod-delete.json')
    * payload.name = experimentName

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And header Idempotency-Key = idempotencyKey
    And request payload
    When method post
    Then status 202

    * def changed = read('classpath:experiments/payloads/pod-delete.json')
    * changed.name = experimentName
    * changed.description = 'Different payload for the same idempotency key'

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And header Idempotency-Key = idempotencyKey
    And request changed
    When method post
    Then status 409
    And match response == { error: 'idempotency key already used with a different payload' }
