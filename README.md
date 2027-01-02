# res-code

Orchestrates LitmusChaos experiments. A small HTTP API persists experiment
requests in PostgreSQL, and a conciliator creates them in Litmus through its
GraphQL API.

The full specification is in [spec/spec.md](spec/spec.md).

## Build

```bash
go build ./cmd/res-code
```

The binary exposes two commands: `server` and `conciliator`.

## Local development

Start PostgreSQL and run the Liquibase migrations:

```bash
docker compose up -d
```

Compose builds the migration image from `Dockerfile.migrations`, starts
PostgreSQL, waits for it to become healthy, and then runs the `migrations`
service. Check that migrations completed before starting the app:

```bash
docker compose logs -f migrations
```

Litmus access details live in `.env.local` at the repository root (never
committed). It already contains the local PostgreSQL DSN.

The conciliator additionally requires `LITMUS_PROJECT_ID` and `LITMUS_INFRA_ID`
in `.env.local`.

## Run

```bash
set -a; . ./.env.local; set +a; go run ./cmd/res-code server
set -a; . ./.env.local; set +a; go run ./cmd/res-code conciliator
```

`name` identifies one experiment. A new name is stored as `PENDING` and returns
`202`. The same name while that row is still `PENDING` returns `409`. The same
name after it is `RECONCILED` or `FAILED` updates that row, sets it back to
`PENDING`, and returns `202` with the original id. A locked row returns `423`.

Submit the example experiment:

```bash
curl -i http://localhost:8080/experiments \
  -H 'Content-Type: application/json' \
  --data-binary @spec/examples/pod-delete/res-code-definition.json
```

## Migrations

Schema migrations are owned by [Liquibase](https://www.liquibase.org/):

- `migrations/changelog.yaml`, `migrations/0001_init.sql`,
  `migrations/0002_drop_idempotency_key.sql`, and
  `migrations/0003_unique_experiment_name.sql` are the changelog.
- `Dockerfile.migrations` builds the `res-code-migrations` image (Liquibase 4.31 with the
  changelog baked in).
- `docker compose up` builds that image and runs the `migrations` service after PostgreSQL
  is healthy.
- The Helm chart runs the same image as a Kubernetes `Job`; the API and conciliator wait for
  the schema before starting.

The initial changeset adopts an existing database created by the previous Go migrator by
recording itself as `MARK_RAN` when `experiments` already exists.

For Kubernetes, build the migration image with:

```bash
docker build -f Dockerfile.migrations -t res-code-migrations:0.1.2 .
```

## Kubernetes

The Helm chart in [charts/res-code](charts/res-code) deploys the API, the conciliator, and a
single-replica PostgreSQL in a separate namespace, and runs the Liquibase migration image as
a `Job`. See the [chart README](charts/res-code/README.md) for required Litmus settings,
image handling, and install/uninstall instructions.

Create the namespace and store the Litmus token in a Secret (prefer this over passing
credentials with `--set`):

```bash
kubectl create namespace res-code
kubectl -n res-code create secret generic res-code-litmus \
  --from-literal=LITMUS_ACCESS_TOKEN='<litmus-access-token>'
```

Then install the release:

```bash
helm install res-code charts/res-code \
  --namespace res-code \
  --set image.tag=0.1.2 \
  --set litmus.endpoint='http://chaos-litmus-frontend-service.litmus.svc.cluster.local:9091/api/query' \
  --set litmus.projectID='<project-id>' \
  --set litmus.infraID='<infra-id>' \
  --set litmus.existingSecret=res-code-litmus \
  --set api.service.type=NodePort \
  --set api.service.nodePort=30100
```

To update an existing release, run the same command with `helm upgrade` instead of
`helm install`.

With the `NodePort` service above, submit experiments to `http://<node-ip>:30100/experiments`:

```bash
curl -i http://<node-ip>:30100/experiments \
  -H 'Content-Type: application/json' \
  --data-binary @spec/examples/pod-delete/res-code-definition.json
```

## Experiment repository

YAML experiment requests can be kept in [experiments/](experiments/). Pushes to `main`
that change YAML files under that directory trigger the
[Apply experiments](.github/workflows/apply-experiments.yaml) workflow; when a push (for
example a merged pull request) adds a YAML file, it joins the Tailscale tailnet, converts
the file to JSON, and submits it to `POST /experiments`. See
[experiments/README.md](experiments/README.md) for the required secrets and variables.

## Test

```bash
go test ./...
go test -race ./...
```

Refresh the manifest golden file with:

```bash
UPDATE_GOLDEN=1 go test ./internal/litmus
```

## Integration tests

The [Karate](karate/raas-integration-tests) tests exercise the API end to end.

### Prerequisites

- Java 17 and Maven.
- A running API, PostgreSQL, and conciliator with Litmus access.

Tests create real experiments and the conciliator submits them to Litmus. There is no
cleanup endpoint, so use a non-production environment.

### Configuration

| Variable | Description |
|---|---|
| `DATABASE_URL` | PostgreSQL DSN used by the API and tests. |
| `LITMUS_ENDPOINT` | Full Litmus GraphQL URL, ending in `/api/query`. |
| `LITMUS_PROJECT_ID` | Litmus project ID. |
| `LITMUS_ACCESS_TOKEN` | Litmus bearer token. |

`baseUrl` is a JVM property, not an environment variable. It defaults to
`http://localhost:8080`.

### Run

From the repository root:

```bash
set -a; . ./.env.local; set +a; mvn test -f karate/raas-integration-tests/pom.xml
```

Override the API URL:

```bash
mvn test -f karate/raas-integration-tests/pom.xml -DbaseUrl=http://192.168.0.1:3000
```
