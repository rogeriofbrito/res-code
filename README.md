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
docker build -f Dockerfile.migrations -t res-code-migrations:0.1.0 .
docker compose up -d
```

Compose starts PostgreSQL, waits for it to become healthy, and then runs the
`migrations` service. Check that migrations completed before starting the app:

```bash
docker compose logs -f migrations
```

Litmus access details live in `.env.local` at the repository root (never
committed). It already contains the local PostgreSQL DSN. Export it for every
local run:

```bash
set -a
. ./.env.local
set +a
```

The conciliator additionally requires `LITMUS_PROJECT_ID` and `LITMUS_INFRA_ID`
in `.env.local`.

## Run

```bash
go run ./cmd/res-code server
go run ./cmd/res-code conciliator
```

Submit the example experiment:

```bash
curl -i http://localhost:8080/experiments \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: busybox-pod-delete-1' \
  --data-binary @spec/examples/pod-delete/res-code-definition.json
```

## Migrations

Schema migrations are owned by [Liquibase](https://www.liquibase.org/):

- `migrations/changelog.yaml` and `migrations/0001_init.sql` are the changelog.
- `Dockerfile.migrations` builds the `res-code-migrations` image (Liquibase 4.31 with the
  changelog baked in).
- `docker compose up` runs the `migrations` service with that image after PostgreSQL is
  healthy.
- The Helm chart runs the same image as a Kubernetes `Job`; the API and conciliator wait for
  the schema before starting.

The initial changeset adopts an existing database created by the previous Go migrator by
recording itself as `MARK_RAN` when `experiments` already exists.

Build the migration image with:

```bash
docker build -f Dockerfile.migrations -t res-code-migrations:0.1.0 .
```

## Kubernetes

The Helm chart in [charts/res-code](charts/res-code) deploys the API, the conciliator, and a
single-replica PostgreSQL in a separate namespace, and runs the Liquibase migration image as
a `Job`. See the [chart README](charts/res-code/README.md) for required Litmus settings,
image handling, and install/uninstall instructions.

```bash
helm install res-code charts/res-code --namespace res-code --create-namespace \
  --set litmus.endpoint='<graphql-url>' \
  --set litmus.projectID='<project-id>' \
  --set litmus.infraID='<infra-id>' \
  --set litmus.accessToken='<token>'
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

Store integration tests run when `TEST_DATABASE_URL` points at a disposable
PostgreSQL database (the test setup drops the res-code tables and applies
`migrations/0001_init.sql` directly):

```bash
TEST_DATABASE_URL='postgres://res_code:res_code@localhost:5432/res_code_test?sslmode=disable' \
  go test ./internal/store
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
