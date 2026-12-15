# res-code Helm chart

Deploys the res-code API, the conciliator, and a single-replica PostgreSQL.

- **API:** `Deployment` + `ClusterIP Service` in the release namespace, port 8080 by
  default, TCP startup/readiness/liveness probes.
- **Conciliator:** `Deployment` in the release namespace, no Service.
- **PostgreSQL:** `StatefulSet` + PVC + `ClusterIP Service` in a **separate namespace**
  created by the chart.
- **Migrations:** a `Job` runs Liquibase (`res-code-migrations`) against the database. Both
  Deployments run a `wait-for-schema` init container, so the application starts only after
  the changelog has been applied.

## Prerequisites

- Kubernetes 1.27+
- Helm 3 or 4
- Both images built from the repository and available to the cluster: `res-code` (app) and
  `res-code-migrations` (Liquibase)

```bash
docker build -t res-code:0.1.0 .
docker build -f Dockerfile.migrations -t res-code-migrations:0.1.0 .

# Example for a kind cluster:
kind load docker-image res-code:0.1.0 res-code-migrations:0.1.0 --name <cluster-name>

# Example for other Kubernetes clusters with containerd nodes:
make load-image IMAGE=res-code:0.1.0 NODES="192.0.1.1 192.0.1.2" SSH_USER=user
make load-image IMAGE=res-code-migrations:0.1.0 NODES="192.0.1.1 192.0.1.2" SSH_USER=user
```

Set `image.repository`/`image.tag` and `migrations.image.repository`/`migrations.image.tag`
if the images live in a registry or use non-default tags. When a tag is empty the chart uses
`Chart.appVersion`.

## Migrations

- Changelogs live in the repository `migrations/` directory and are baked into the
  `res-code-migrations` image.
- The `Job` is a normal chart resource, created once with the release. Its name includes a
  hash of its pod template and migration values, so changing `migrations.image.tag` (or
  other migration settings) creates a new Job and Helm removes the old one; Kubernetes Job
  pod templates are immutable. **Bump the image tag whenever the changelog changes.**
- Liquibase is idempotent; an unchanged Job is not re-run on upgrades.
- The initial changeset adopts an existing schema (it is recorded as `MARK_RAN` when the
  `experiments` table already exists).

## Required Litmus configuration

The conciliator requires a reachable Litmus GraphQL endpoint and its identifiers:

| Value | Description |
|---|---|
| `litmus.endpoint` | GraphQL URL, e.g. `http://chaos-litmus-frontend-service.litmus.svc.cluster.local:9091/api/query` |
| `litmus.projectID` | Litmus project identifier |
| `litmus.infraID` | Litmus infrastructure identifier |
| `litmus.accessToken` | Token when `litmus.authMode=static_token` (default) |
| `litmus.authEndpoint`, `litmus.username`, `litmus.password` | Required when `litmus.authMode=password` |

`litmus.endpoint`, `litmus.projectID`, and `litmus.infraID` are always required.
Missing credentials fail the render with a clear message. Prefer an existing Secret over
credentials in values or `--set`, which end up in shell history:

```bash
kubectl create namespace res-code
kubectl -n res-code create secret generic res-code-litmus \
  --from-literal=LITMUS_ACCESS_TOKEN='<token>'

helm install res-code charts/res-code \
  --namespace res-code \
  --set image.tag=0.1.0 \
  --set litmus.endpoint='http://chaos-litmus-frontend-service.litmus.svc.cluster.local:9091/api/query' \
  --set litmus.projectID='<project-id>' \
  --set litmus.infraID='<infra-id>' \
  --set litmus.existingSecret=res-code-litmus
```

For `authMode=password`, the existing Secret must contain `LITMUS_AUTH_ENDPOINT`,
`LITMUS_USERNAME`, and `LITMUS_PASSWORD`. For `static_token`, it must contain
`LITMUS_ACCESS_TOKEN`.

Without `litmus.existingSecret`, the chart creates the Secret from the `litmus.*`
credential values. The conciliator mounts it with `envFrom`, so keys must be the env var
names listed above.

The conciliator submits workflows to the Litmus admin namespace compiled into the binary
(currently `litmus`).

## Install

```bash
helm install res-code charts/res-code \
  --namespace res-code \
  --create-namespace \
  --set image.tag=0.1.0 \
  --set litmus.endpoint='<graphql-url>' \
  --set litmus.projectID='<project-id>' \
  --set litmus.infraID='<infra-id>' \
  --set litmus.accessToken='<token>'
```

The release namespace must exist unless `--create-namespace` is used. The chart creates the
PostgreSQL namespace itself; it defaults to `<release-namespace>-postgres` and can be
changed with `postgres.namespace`. It must differ from the release namespace.

## Verify the render without a cluster

The chart fails fast on missing Litmus values, so pass dummies:

```bash
helm lint charts/res-code --strict \
  --set litmus.endpoint=http://litmus.example/api/query \
  --set litmus.projectID=test \
  --set litmus.infraID=test \
  --set litmus.accessToken=test \
  --set postgres.auth.password=test

helm template res-code charts/res-code --namespace res-code \
  --set litmus.endpoint=http://litmus.example/api/query \
  --set litmus.projectID=test \
  --set litmus.infraID=test \
  --set litmus.accessToken=test
```

## Access the API

```bash
kubectl -n res-code port-forward svc/res-code-api 8080:8080

curl -i http://localhost:8080/experiments \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: example-1' \
  --data-binary @spec/examples/pod-delete/res-code-definition.json
```

To expose the API through a NodePort instead, install or upgrade with:

```bash
helm upgrade --install res-code charts/res-code -n res-code \
  --set api.service.type=NodePort \
  --set api.service.nodePort=30080
```

Then call `http://<node-ip>:30080/experiments`. Omit `api.service.nodePort` to let Kubernetes
allocate one; the release NOTES show how to read it.

## Persistence and uninstall

PostgreSQL data lives on a PVC created by the StatefulSet (`postgres.persistence.size`,
default `1Gi`). **`helm uninstall` deletes the PostgreSQL namespace and all of its data.**
Back up anything you need first, or set `postgres.createNamespace=false` and pre-create a
dedicated namespace that the chart will not own.

## Values

| Key | Default | Description |
|---|---|---|
| `image.repository` | `res-code` | Application image repository |
| `image.tag` | `Chart.appVersion` | Application image tag |
| `image.pullPolicy` | `IfNotPresent` | Image pull policy |
| `migrations.image.repository` | `res-code-migrations` | Liquibase migration image repository |
| `migrations.image.tag` | `Chart.appVersion` | Migration image tag; bump when the changelog changes |
| `migrations.image.pullPolicy` | `IfNotPresent` | Migration image pull policy |
| `migrations.backoffLimit` | `6` | Job retry limit |
| `migrations.activeDeadlineSeconds` | `600` | Job deadline |
| `migrations.resources` | `{}` | Migration Job resources |
| `api.replicas` | `2` | API replicas |
| `api.port` | `8080` | API container/service port; also sets `HTTP_ADDR` |
| `api.service.type` | `ClusterIP` | API Service type: `ClusterIP` or `NodePort` |
| `api.service.nodePort` | `""` | Optional fixed nodePort (requires `api.service.type=NodePort`); empty lets Kubernetes allocate one |
| `api.terminationGracePeriodSeconds` | `45` | Must exceed `config.shutdownGrace` |
| `api.resources` | `{}` | API resources |
| `conciliator.replicas` | `1` | Conciliator replicas (safe to scale) |
| `conciliator.terminationGracePeriodSeconds` | `45` | Must exceed `config.shutdownGrace` |
| `conciliator.resources` | `{}` | Conciliator resources |
| `config.dbMaxConns` | `10` | `DB_MAX_CONNS` |
| `config.logLevel` | `info` | `LOG_LEVEL` |
| `config.shutdownGrace` | `30s` | `SHUTDOWN_GRACE` |
| `config.pollInterval` | `2s` | `POLL_INTERVAL` |
| `config.reconcileTimeout` | `30s` | `RECONCILE_TIMEOUT` (must exceed `config.litmusTimeout`) |
| `config.litmusTimeout` | `15s` | `LITMUS_TIMEOUT` |
| `config.litmusAllowedExperiments` | `pod-delete,pod-cpu-hog,pod-memory-hog,network-loss` | `LITMUS_ALLOWED_EXPERIMENTS` |
| `litmus.endpoint` | — | Required GraphQL endpoint |
| `litmus.authMode` | `static_token` | `static_token` or `password` |
| `litmus.projectID` | — | Required project identifier |
| `litmus.infraID` | — | Required infrastructure identifier |
| `litmus.chaosServiceAccount` | `litmus-admin` | `LITMUS_CHAOS_SERVICE_ACCOUNT` |
| `litmus.existingSecret` | `""` | Existing Secret with Litmus credentials |
| `postgres.namespace` | `<release-namespace>-postgres` | Dedicated PostgreSQL namespace |
| `postgres.createNamespace` | `true` | Create the PostgreSQL namespace |
| `postgres.image` | `postgres:17-alpine` | PostgreSQL image |
| `postgres.auth.username` | `res_code` | PostgreSQL user |
| `postgres.auth.password` | generated | PostgreSQL password; preserved on upgrade when empty |
| `postgres.auth.database` | `res_code` | PostgreSQL database |
| `postgres.persistence.size` | `1Gi` | PVC size |
| `postgres.persistence.storageClass` | `""` | PVC storage class |
| `postgres.resources` | small requests/limits | PostgreSQL resources |
| `serviceAccount.create` | `true` | Create a ServiceAccount (no token automounted) |
| `imagePullSecrets` | `[]` | Pull secrets |

`api.podAnnotations`, `conciliator.podAnnotations`, and per-workload `nodeSelector`,
`tolerations`, and `affinity` are also supported.
