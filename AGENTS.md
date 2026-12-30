# AGENTS.md

Shared instructions for coding agents working in this repository.

## Project overview

`res-code` orchestrates LitmusChaos experiments. It is a single Go binary with two
subcommands:

- `server` — exposes `POST /experiments` and `GET /healthz` (default `:8080`). Validates
  requests, persists them in PostgreSQL as `PENDING`.
- `conciliator` — polls PostgreSQL, claims one `PENDING` row at a time, renders a Litmus
  manifest, submits it to the Litmus GraphQL API (`saveChaosExperiment`), and records
  `RECONCILED` or `FAILED`. Serves `GET /healthz` on `HEALTH_ADDR` (default `:8081`).

`spec/spec.md` is the authoritative specification. `README.md` documents local
development, migration, Kubernetes, and test workflows. If you change behavior, keep the
spec, implementation, and tests consistent; update `spec/examples/pod-delete/` and golden
files when the request model or manifest changes.

## Repository layout

| Path | Purpose |
|---|---|
| `cmd/res-code/` | Entrypoint and subcommands (`server`, `conciliator`) |
| `internal/api/` | HTTP handler, strict decoding, responses, idempotency |
| `internal/model/` | Request model, defaults, validation |
| `internal/store/` | PostgreSQL access and claim query |
| `internal/reconcile/` | Conciliator loop and state transitions |
| `internal/litmus/` | Manifest renderer, templates, GraphQL client, testdata |
| `internal/config/` | Environment configuration loading/validation |
| `internal/health/` | `/healthz` handler |
| `migrations/` | Liquibase changelog and SQL (not run by the Go binary) |
| `charts/res-code/` | Helm chart (API, conciliator, PostgreSQL, migration Job) |
| `experiments/` | YAML experiment requests submitted by the GitHub Actions workflow |
| `spec/` | Specification and canonical examples |
| `karate/raas-integration-tests/` | End-to-end Karate/Maven integration tests |

## Toolchain and dependencies

- Required tools (Go, Java, Maven, Helm, actionlint) are managed with
  [asdf](https://asdf-vm.com/) using the versions pinned in `.tool-versions`. Run
  `asdf install` after cloning or whenever `.tool-versions` changes.
- Go 1.26.1 (see `go.mod`, `.tool-versions`). Direct dependencies are limited to
  `github.com/jackc/pgx/v5` and `gopkg.in/yaml.v3`; prefer the standard library.
- Java 17 + Maven for Karate tests, Helm 4 for the chart, Liquibase 4.31 for migrations,
  `actionlint` for workflows (versions in `.tool-versions`).
- Logging uses `log/slog` JSON to stdout. Follow the event names in spec §8. Never log
  tokens, passwords, or full `DATABASE_URL` credentials.
- Commit messages follow Conventional Commits style seen in history (`feat:`, `fix:`,
  `test:`, `docs:`).

## Common commands

### Build and unit tests

```bash
go build ./cmd/res-code
go test ./...
go test -race ./...
```

Golden files for manifest rendering live under `internal/litmus/testdata/`. Refresh them
only when the renderer or pinned Litmus template changes:

```bash
UPDATE_GOLDEN=1 go test ./internal/litmus
```

### Local development

Start PostgreSQL + migrations (Compose builds the Liquibase migration image from
`Dockerfile.migrations`), and wait for the `migrations` service to exit before starting the
app:

```bash
docker compose up -d
docker compose logs -f migrations
```

Local development also requires a Litmus instance running in a kind cluster. Use the
`kind-litmus` kubectl context; Litmus runs in the `litmus` namespace behind the
`chaos-litmus-frontend-service` service. All Litmus settings in `.env.local` (endpoint,
project ID, infra ID, and access token) refer to this instance, with the endpoint expected
at `http://localhost:8185/api/query`. If port 8185 is not in use, start a port-forward
before running the app:

```bash
kubectl --context kind-litmus -n litmus \
  port-forward svc/chaos-litmus-frontend-service 8185:9091
```

If port 8185 is already in use, the Litmus port-forward is already up.

`.env.local` (gitignored) holds the local PostgreSQL DSN and Litmus access settings. Every
locally started process must source it:

```bash
set -a; . ./.env.local; set +a; go run ./cmd/res-code server
set -a; . ./.env.local; set +a; go run ./cmd/res-code conciliator
```

The conciliator additionally requires `LITMUS_PROJECT_ID` and `LITMUS_INFRA_ID` in
`.env.local`. The server only needs `DATABASE_URL`.

Submit the canonical example:

```bash
curl -i http://localhost:8080/experiments \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: busybox-pod-delete-1' \
  --data-binary @spec/examples/pod-delete/res-code-definition.json
```

`.vscode/launch.json` defines the compound launch configuration
`res-code: server + conciliator`, which runs both processes with `.env.local`.

### Karate integration tests

Requires Java 17, Maven, a running API/PostgreSQL/conciliator stack, and real Litmus
access. **Tests create real experiments and there is no cleanup endpoint** — use a
non-production environment only.

The tests read `DATABASE_URL`, `LITMUS_ENDPOINT`, `LITMUS_PROJECT_ID`, and
`LITMUS_ACCESS_TOKEN` from the environment. API URL comes from the `baseUrl` JVM property,
then `RES_CODE_BASE_URL`, defaulting to `http://localhost:8080`:

```bash
set -a; . ./.env.local; set +a; mvn test -f karate/raas-integration-tests/pom.xml
mvn test -f karate/raas-integration-tests/pom.xml -DbaseUrl=http://192.168.0.1:3000
```

## Design invariants to preserve

- **Claim/reconcile transaction:** one transaction per row with
  `SELECT ... WHERE status = 'PENDING' ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED`,
  a separate `UPDATE` after the Litmus call, and the lock held across the call. On crash
  or rollback the row stays `PENDING`. Do not introduce lease columns, combined
  CTE/UPDATE statements, or intermediate claim updates.
- **State machine:** `PENDING` → `RECONCILED` or `FAILED`; both terminal. Failed
  experiments are not retried automatically (at-least-once, not exactly-once).
- **Idempotency:** same `Idempotency-Key` + canonically equal spec returns the original
  record with `202` and `Idempotent-Replayed: true`; different spec returns `409`.
- **HTTP contract:** strict JSON decoding rejects unknown fields; 1 MiB body limit; status
  codes and error bodies per spec §4.3.
- **Configuration:** environment variables only, validated at startup (spec §7).
  `RECONCILE_TIMEOUT` must exceed `LITMUS_TIMEOUT`.
- **Manifest rendering:** fixed Go `text/template` files only, never user-supplied
  templates; escape user values; validate rendered YAML before sending. Resource name is
  the sanitized experiment name truncated to 54 chars plus `-` and the first 8 hex chars of
  the experiment UUID. `TOTAL_CHAOS_DURATION` is emitted exactly once.
- **Migrations:** owned by Liquibase, not the Go binary. Add new SQL files and reference
  them from `migrations/changelog.yaml`. Bump the migration image tag whenever the
  changelog changes; the Helm Job only reruns for a new image tag.
- **Experiment workflow:** adding YAML files under `experiments/` on `main` triggers
  `.github/workflows/apply-experiments.yaml`, which converts YAML to JSON and submits with
  a deterministic idempotency key. Existing files modified later are not resubmitted.

## Security rules

- Never commit `.env.local`, tokens, passwords, or cluster secrets. `.env*` is gitignored
  for this reason; keep it that way.
- Never paste credentials into documentation, tests, examples, or agent instructions.
- The HTTP API is intentionally unauthenticated in v1; do not expose it publicly.
- All database access must use parameterized queries.

## Testing expectations

- Add table tests for validation changes and error mapping.
- Keep manifest golden tests and the Litmus client fixtures in sync with template or
  contract changes.
- Run `go test -race ./...` before finishing.
- The Karate integration tests are mandatory and require a live environment. Before
  finishing any implementation, run the Karate suite and either update existing scenarios
  or add new ones to cover the changes.
