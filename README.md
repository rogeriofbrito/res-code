# res-code

Orchestrates LitmusChaos experiments. A small HTTP API persists experiment
requests in PostgreSQL, and a conciliator creates them in Litmus through its
GraphQL API.

The full specification is in [spec/spec.md](spec/spec.md).

## Build

```bash
go build ./cmd/res-code
```

The binary exposes three commands: `server`, `conciliator`, and `migrate up`.

## Local development

Start PostgreSQL:

```bash
docker compose up -d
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
go run ./cmd/res-code migrate up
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

## Test

```bash
go test ./...
go test -race ./...
```

Store integration tests run when `TEST_DATABASE_URL` points at a disposable
PostgreSQL database (the test setup drops the res-code tables):

```bash
TEST_DATABASE_URL='postgres://res_code:res_code@localhost:5432/res_code_test?sslmode=disable' \
  go test ./internal/store
```

Refresh the manifest golden file with:

```bash
UPDATE_GOLDEN=1 go test ./internal/litmus
```
