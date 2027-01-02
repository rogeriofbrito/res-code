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

    * def litmus = Java.type('experiments.LitmusExperiment')
    * def litmusExperiment = litmus.findByName(experimentName)
    * match litmusExperiment.name == experimentName
    * match litmusExperiment.experiment_id == '#regex ^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
    * match litmusExperiment.experiment_id != response.id
    * assert litmus.existsById(response.id) == false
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

  Scenario: existing name updates the row and the Litmus experiment
    * def UUID = Java.type('java.util.UUID')
    * def db = Java.type('experiments.ExperimentDatabase')
    * def suffix = UUID.randomUUID().toString()
    * def experimentName = 'karate-' + suffix.substring(0, 8)
    * def payload = read('classpath:experiments/payloads/pod-delete.json')
    * payload.name = experimentName
    * payload.labels['res-code.io/reconcile-delay'] = '8s'

    # The label keeps reconciliation from finishing before the next post.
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
    Then status 409
    And match header Content-Type == 'application/json'
    And match response == { error: 'experiment is pending', field: 'name' }
    * match db.countByName(experimentName) == 1

    * def row = db.awaitStatus(first.id, 'RECONCILED', 60)
    * match row.id == first.id
    * match row.name == experimentName
    * match row.status == 'RECONCILED'
    * def storedSpec = JSON.parse(row.spec)
    * def expectedSpec = read('classpath:experiments/payloads/pod-delete.json')
    * expectedSpec.name = experimentName
    * expectedSpec.target.kind = 'Deployment'
    * expectedSpec.labels['res-code.io/reconcile-delay'] = '8s'
    * match storedSpec == expectedSpec

    * def litmus = Java.type('experiments.LitmusExperiment')
    * def createdInLitmus = litmus.findByName(experimentName)
    * match createdInLitmus.name == experimentName
    * match createdInLitmus.experiment_id != first.id
    * assert litmus.existsById(first.id) == false
    * match createdInLitmus.chaos_engine.metadata.labels['res-code.io/reconcile-delay'] == '#notpresent'

    * def changed = read('classpath:experiments/payloads/pod-delete.json')
    * changed.name = experimentName
    * changed.description = 'Updated payload for the same experiment name'
    * changed.chaos.duration = '30s'
    * changed.chaos.parameters.TOTAL_CHAOS_DURATION = '30'

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And request changed
    When method post
    Then status 202
    * assert (responseHeaders['Idempotent-Replayed'] || responseHeaders['idempotent-replayed']) == null
    * match response.id == first.id
    * match response.created_at == first.created_at
    * match response.status == 'PENDING'
    * match db.countByName(experimentName) == 1

    * def row = db.awaitStatus(first.id, 'RECONCILED', 60)
    * match row.id == first.id
    * match row.name == experimentName
    * match row.status == 'RECONCILED'
    * def storedSpec = JSON.parse(row.spec)
    * changed.target.kind = 'Deployment'
    * match storedSpec == changed

    # The Litmus experiment was not deleted, so this post updates that same
    # experiment instead of saving a second id under the same name.
    * def litmusExperiment = litmus.findByName(experimentName)
    * match litmusExperiment.experiment_id == createdInLitmus.experiment_id
    * match litmusExperiment.name == experimentName
    * def envList = litmusExperiment.chaos_engine.spec.experiments[0].spec.components.env
    * def env = {}
    * karate.forEach(envList, function(item) { env[item.name] = item.value })
    * match env.TOTAL_CHAOS_DURATION == '30'

  Scenario: locked row returns 423
    * def UUID = Java.type('java.util.UUID')
    * def db = Java.type('experiments.ExperimentDatabase')
    * def suffix = UUID.randomUUID().toString()
    * def experimentName = 'karate-' + suffix.substring(0, 8)
    * def payload = read('classpath:experiments/payloads/pod-delete.json')
    * payload.name = experimentName
    * payload.labels['res-code.io/reconcile-delay'] = '8s'

    # The conciliator reads this label from the stored spec and sleeps that
    # long while it holds the row lock, before calling Litmus.
    Given path 'experiments'
    And header Content-Type = 'application/json'
    And request payload
    When method post
    Then status 202
    * def created = response

    # POLL_INTERVAL is 2s. Four seconds is long enough for the conciliator to
    # claim the row and still inside the 8s delay, so the row is locked.
    * eval Java.type('java.lang.Thread').sleep(4000)

    * def rejected = read('classpath:experiments/payloads/pod-delete.json')
    * rejected.name = experimentName
    * rejected.description = 'rejected-while-locked'

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And request rejected
    When method post
    Then status 423
    And match header Content-Type == 'application/json'
    And match response == { error: 'experiment is locked', field: 'name' }

    * def row = db.awaitStatus(created.id, 'RECONCILED', 60)
    * def storedSpec = JSON.parse(row.spec)
    * match storedSpec.description != 'rejected-while-locked'

  Scenario: deleted Litmus experiment is created again
    * def UUID = Java.type('java.util.UUID')
    * def db = Java.type('experiments.ExperimentDatabase')
    * def litmus = Java.type('experiments.LitmusExperiment')
    * def suffix = UUID.randomUUID().toString()
    * def experimentName = 'karate-' + suffix.substring(0, 8)
    * def payload = read('classpath:experiments/payloads/pod-delete.json')
    * payload.name = experimentName

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And request payload
    When method post
    Then status 202
    * def first = response

    * def row = db.awaitStatus(first.id, 'RECONCILED', 60)
    * match row.id == first.id
    * match row.name == experimentName

    * def created = litmus.findByName(experimentName)
    * match created.name == experimentName
    * match created.experiment_id == '#regex ^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
    * match created.experiment_id != first.id
    * assert litmus.existsById(first.id) == false

    # Litmus soft-deletes by id. Saving that same id again fails, so the next
    # post must create a new experiment with a new id and the same name.
    * eval litmus.delete(created.experiment_id)
    * assert litmus.existsByName(experimentName) == false
    * assert litmus.existsById(created.experiment_id) == false

    * def changed = read('classpath:experiments/payloads/pod-delete.json')
    * changed.name = experimentName
    * changed.chaos.duration = '30s'
    * changed.chaos.parameters.TOTAL_CHAOS_DURATION = '30'

    Given path 'experiments'
    And header Content-Type = 'application/json'
    And request changed
    When method post
    Then status 202
    * match response.id == first.id
    * match response.created_at == first.created_at
    * match response.status == 'PENDING'
    * match db.countByName(experimentName) == 1

    * def row = db.awaitStatus(first.id, 'RECONCILED', 60)
    * match row.id == first.id
    * match row.status == 'RECONCILED'

    * def recreated = litmus.findByName(experimentName)
    * match recreated.name == experimentName
    * match recreated.experiment_id == '#regex ^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
    * match recreated.experiment_id != first.id
    * match recreated.experiment_id != created.experiment_id
    * assert litmus.existsById(first.id) == false
    * match recreated.chaos_engine.metadata.labels['res-code.io/experiment-id'] == first.id
    * def envList = recreated.chaos_engine.spec.experiments[0].spec.components.env
    * def env = {}
    * karate.forEach(envList, function(item) { env[item.name] = item.value })
    * match env.TOTAL_CHAOS_DURATION == '30'
