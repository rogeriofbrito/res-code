Feature: POST /experiments

  Background:
    * url baseUrl

  Scenario: create and reconcile an experiment
    * def UUID = Java.type('java.util.UUID')
    * def suffix = UUID.randomUUID().toString()
    * def experimentName = 'karate-' + suffix.substring(0, 8)
    * def payload = read('classpath:experiments/payloads/pod-delete.json')
    * payload.name = experimentName

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And request payload
    When method post
    Then status 202
    And match header Content-Type == 'application/json'
    And match response == { id: '#string', status: 'PENDING', created_at: '#string' }
    And match response.id == '#regex ^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
    * assert Java.type('java.time.Instant').parse(response.created_at) != null
    * assert (responseHeaders['Idempotent-Replayed'] || responseHeaders['idempotent-replayed']) == null

    * def row = Java.type('experiments.ExperimentDatabase').awaitStatus(response.id, 'RECONCILED', 60)
    * match row.id == response.id
    * match row.name == experimentName
    * match row.status == 'RECONCILED'
    * def storedSpec = JSON.parse(row.spec)
    * def expectedSpec = read('classpath:experiments/payloads/pod-delete.json')
    * expectedSpec.name = experimentName
    * expectedSpec.target.kind = 'Deployment'
    * match storedSpec == expectedSpec

    * def litmusExperiment = Java.type('experiments.LitmusExperiment').findById(response.id)
    * match litmusExperiment.experiment_id == response.id
    * match litmusExperiment.name == experimentName + '-' + response.id.substring(0, 8)
    * def chaosEngine = litmusExperiment.chaos_engine
    * match chaosEngine.kind == 'ChaosEngine'
    * match chaosEngine.metadata.labels['res-code.io/experiment-id'] == response.id
    * match chaosEngine.spec.appinfo.appns == payload.target.namespace
    * match chaosEngine.spec.appinfo.applabel == 'app=busybox'
    * match chaosEngine.spec.appinfo.appkind == payload.target.kind
    * match chaosEngine.spec.experiments[0].name == payload.chaos.experiment
    * def envList = chaosEngine.spec.experiments[0].spec.components.env
    * def env = {}
    * karate.forEach(envList, function(item) { env[item.name] = item.value })
    * match env == { TOTAL_CHAOS_DURATION: '60', FORCE: 'false', PODS_AFFECTED_PERC: '100', TARGET_CONTAINER: 'busybox' }
    * match chaosEngine.spec.experiments[0].spec.probe == payload.chaos.probe

  Scenario: identical requests create distinct experiments
    * def UUID = Java.type('java.util.UUID')
    * def suffix = UUID.randomUUID().toString()
    * def experimentName = 'karate-' + suffix.substring(0, 8)
    * def payload = read('classpath:experiments/payloads/pod-delete.json')
    * payload.name = experimentName

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And request payload
    When method post
    Then status 202
    * assert (responseHeaders['Idempotent-Replayed'] || responseHeaders['idempotent-replayed']) == null
    * def first = response

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And request payload
    When method post
    Then status 202
    * assert (responseHeaders['Idempotent-Replayed'] || responseHeaders['idempotent-replayed']) == null
    * match response.id != first.id
    * match response.status == 'PENDING'

  Scenario: Idempotency-Key header is ignored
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
    * assert (responseHeaders['Idempotent-Replayed'] || responseHeaders['idempotent-replayed']) == null
    * def first = response

    * def changed = read('classpath:experiments/payloads/pod-delete.json')
    * changed.name = experimentName
    * changed.description = 'Different payload sent with the same ignored header'

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And header Idempotency-Key = idempotencyKey
    And request changed
    When method post
    Then status 202
    * assert (responseHeaders['Idempotent-Replayed'] || responseHeaders['idempotent-replayed']) == null
    * match response.id != first.id
    * match response.status == 'PENDING'
