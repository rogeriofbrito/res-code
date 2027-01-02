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
| `internal/api/` | HTTP handler, strict decoding, responses |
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
  `github.com/jackc/pgx/v5`, `github.com/google/uuid`, and `gopkg.in/yaml.v3`; prefer the
  standard library.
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
docker compose wait migrations
```

`docker compose wait migrations` returns when that container exits and propagates its
exit code. Do not use `docker compose logs -f migrations` here: `-f` never returns, so
the port cleanup and process start below never run. A non-zero wait status means
migrations failed — do not start the app.

Before starting the Litmus port-forward, the API, or the conciliator, free their listen
ports with `fuser`. A process already bound to one of them is stale: kill it and start
fresh. Do not reuse an existing listener.

| Port | Listener |
|---|---|
| 8185 | Litmus port-forward |
| 8080 | API (`server`) |
| 8081 | Conciliator `/healthz` only |

`fuser PORT/tcp` exits 0 when something is bound and non-zero when the port is free. A
free port is not an error. `fuser -k` sends `SIGKILL`; do not pass `-i`.

```bash
for port in 8185 8080 8081; do
  if fuser "${port}/tcp" >/dev/null 2>&1; then
    fuser -k "${port}/tcp"
  fi
done
```

Local development also requires a Litmus instance running in a kind cluster. Use the
`kind-litmus` kubectl context; Litmus runs in the `litmus` namespace behind the
`chaos-litmus-frontend-service` service. All Litmus settings in `.env.local` (endpoint,
project ID, infra ID, and access token) refer to this instance, with the endpoint expected
at `http://localhost:8185/api/query`. After the ports above are free, start a port-forward
before running the app. Background it, same as the API and conciliator, so it does not
block the commands that follow:

```bash
kubectl --context kind-litmus -n litmus \
  port-forward svc/chaos-litmus-frontend-service 8185:9091 &
```

`.env.local` (gitignored) holds the local PostgreSQL DSN and Litmus access settings. Every
locally started process must source it:

```bash
set -a; . ./.env.local; set +a; go run ./cmd/res-code server &
set -a; . ./.env.local; set +a; go run ./cmd/res-code conciliator &
```

The conciliator additionally requires `LITMUS_PROJECT_ID` and `LITMUS_INFRA_ID` in
`.env.local`. The server only needs `DATABASE_URL`.

`go run` compiles before it listens. Do not submit an experiment, or run Karate, until
both health checks succeed:

```bash
until curl -fsS http://localhost:8080/healthz >/dev/null \
  && curl -fsS http://localhost:8081/healthz >/dev/null; do
  sleep 1
done
```

Submit the canonical example:

```bash
curl -i http://localhost:8080/experiments \
  -H 'Content-Type: application/json' \
  --data-binary @spec/examples/pod-delete/res-code-definition.json
```

`.vscode/launch.json` defines the compound launch configuration
`res-code: server + conciliator`, which runs both processes with `.env.local`. It does
not free ports. Run the `fuser` loop above first if a previous server, conciliator, or
port-forward is still bound. To debug both processes under the VS Code debugger, follow
Debugging with debugmcp below instead of `go run`. That path must not kill port `8185`.

### Debugging with VS Code (debugmcp)

Drive the VS Code debugger through the `debugmcp` MCP server (Delve, via the Go
extension). Tool names may be namespaced by the client (`debugmcp.start_debugging`,
`mcp__debugmcp__start_debugging`); use the names below. If the `debug-live` skill is
available, load it first and follow it. Do not add temporary logs, prints, or
`fmt`/`slog` probes to inspect runtime state. Never evaluate or log tokens, passwords,
or a full `DATABASE_URL`.

A new debug session launches both processes with the compound configuration
`res-code: server + conciliator`. It loads `.env.local`. It does not start PostgreSQL,
migrations, or the Litmus port-forward, and it does not free ports.

**Dependencies must already be up.** Do not start a debug session against a cold
machine. PostgreSQL must be running and migrations must have completed
(`docker compose up -d`, then `docker compose wait migrations` — see Local
development). The Litmus port-forward must already be listening on `8185`. Do not kill
port `8185` while preparing a debug session; that listener is a dependency. Do not also
`go run` the server or conciliator — the debugger owns ports `8080` and `8081`.

**API and conciliator ports must be free.** Before `start_debugging`, verify that
`8080` and `8081` are not open. A bound port is a previous server or conciliator; the
debug launch will fail to bind. Free only those two ports, then verify again. A free
port is not an error. Do not pass `-i` to `fuser`. Do not include `8185` — the
three-port loop in Local development kills the Litmus port-forward.

```bash
for port in 8080 8081; do
  if fuser "${port}/tcp" >/dev/null 2>&1; then
    fuser -k "${port}/tcp"
  fi
done
for port in 8080 8081; do
  if fuser "${port}/tcp" >/dev/null 2>&1; then
    echo "port ${port} is still in use" >&2
    exit 1
  fi
done
```

**Start.** `start_debugging` returns when a breakpoint is hit or the process exits.
Set a breakpoint that both processes reach during initialization before calling it.
Otherwise the session runs past the point you needed and you learn nothing.

Both `runServer` and `runConciliator` call `store.Open` (`internal/store/store.go`).
One breakpoint there pauses each process. Put it on the first executable line of
`Open` (the `pgxpool.ParseConfig` call), not on the function signature. Re-read the
file for the current line; do not reuse a stale number.

1. `add_breakpoint` with the absolute path of `internal/store/store.go` and that line.
2. `start_debugging` with `fileFullPath` set to the absolute path of
   `cmd/res-code/main.go`, `workingDirectory` set to the repository root, and
   `configurationName` set to `res-code: server + conciliator`.
3. Both processes should pause at that breakpoint. Confirm each pause with
   `get_debug_status` (`waitForPauseSeconds` while a process is still starting). One
   pause is not enough — the compound launches two processes.
4. `continue_execution` for each paused process. Do not step through startup unless
   startup itself is under investigation.
5. If startup succeeded, both processes keep running and the health checks pass:

```bash
until curl -fsS http://localhost:8080/healthz >/dev/null \
  && curl -fsS http://localhost:8081/healthz >/dev/null; do
  sleep 1
done
```

If a process terminates instead of pausing, or a health check never succeeds, stop and
read the failure. Do not submit an experiment or run Karate until both checks pass.

**Investigate.** With both processes running, use debugmcp on the path under test:

- `add_breakpoint` (optional condition) at the decision, error branch, or data
  boundary. Prefer `add_logpoint` on loops and hot paths so a pause does not distort
  timing.
- `continue_execution` until the next breakpoint. `pause_execution` only when a process
  is running and no breakpoint will stop it.
- `step_over`, `step_into`, and `step_out` once paused.
- `list_variable_names` for names and types, then `get_variables_values` with the
  specific `variableNames` you need. It will not dump the whole scope. Do not try to
  read values redacted as possible secrets.
- `evaluate_expression` to test a hypothesis in the paused frame. Do not evaluate
  expressions that print secrets.

Trace a wrong value back to where it first becomes wrong. Do not stop at the first
symptom.

**Tests while paused.** A breakpoint on an API or conciliator request or response path
keeps that process stopped until `continue_execution`. A client waiting on that
response — the Karate suite, `curl`, or any other call to the API or conciliator —
will not return until you continue. Do not run that client in the foreground: you
cannot continue the debugger while you are blocked on the client, and the client
cannot finish while the process is paused. Whenever you run a test or other request
against the API or conciliator during a debug session, start it in the background,
`continue_execution` so the paused process can respond, then read the client's result.

**Finish.** Remove every breakpoint you added (`remove_breakpoint` for each, or
`clear_all_breakpoints` when every breakpoint in the session is one you placed). Then
call `stop_debugging`. The compound stops both processes. Do not leave breakpoints set
for the next session.

### Karate integration tests

Requires Java 17, Maven, a running API/PostgreSQL/conciliator stack, and real Litmus
access. Start that stack with the local development commands above, including the
`fuser` cleanup, and wait for both `/healthz` endpoints. **Tests create real experiments
and there is no cleanup endpoint** — use a non-production environment only.

The tests read `DATABASE_URL`, `LITMUS_ENDPOINT`, `LITMUS_PROJECT_ID`, and
`LITMUS_ACCESS_TOKEN` from the environment. API URL comes from the `baseUrl` JVM property,
then `RES_CODE_BASE_URL`, defaulting to `http://localhost:8080`:

```bash
set -a; . ./.env.local; set +a; mvn test -f karate/raas-integration-tests/pom.xml
```

If a debug session is active, do not run this in the foreground. A breakpoint on a
request or response path keeps the API or conciliator paused until `continue_execution`,
so a foreground Maven process and the debugger deadlock. Start the suite in the
background, continue the paused process, then read the result. See Debugging with
debugmcp.

## Design invariants to preserve

- **Claim/reconcile transaction:** one transaction per row with
  `SELECT ... WHERE status = 'PENDING' ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED`,
  a separate `UPDATE` after the Litmus call, and the lock held across the call. On crash
  or rollback the row stays `PENDING`. Do not introduce lease columns, combined
  CTE/UPDATE statements, or intermediate claim updates.
- **State machine:** `PENDING` → `RECONCILED` or `FAILED`. Both are terminal for
  the conciliator. Failed experiments are not retried automatically. `name` is
  unique. A post of a `PENDING` name returns `409`. A post of a terminal name
  re-queues that row. A locked row returns `423`.
- **HTTP contract:** strict JSON decoding rejects unknown fields; 1 MiB body limit; status
  codes and error bodies per spec §4.3.
- **Configuration:** environment variables only, validated at startup (spec §7).
  `RECONCILE_TIMEOUT` must exceed `LITMUS_TIMEOUT`.
- **Manifest rendering:** fixed Go `text/template` files only, never user-supplied
  templates; escape user values; validate rendered YAML before sending. Resource name is
  the sanitized experiment name truncated to 63 characters, with no id suffix. The Litmus
  save id is the existing experiment's id when that name is still present, and a new
  random UUID when it is not. The manifest label `res-code.io/experiment-id` remains the
  row UUID. `TOTAL_CHAOS_DURATION` is emitted exactly once.
- **Migrations:** owned by Liquibase, not the Go binary. Add new SQL files and reference
  them from `migrations/changelog.yaml`. Bump the migration image tag whenever the
  changelog changes; the Helm Job only reruns for a new image tag.
- **Experiment workflow:** adding YAML files under `experiments/` on `main` triggers
  `.github/workflows/apply-experiments.yaml`, which converts YAML to JSON and submits it.
  Existing files modified later are not resubmitted. Re-running the workflow for an
  already submitted file creates another experiment.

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
