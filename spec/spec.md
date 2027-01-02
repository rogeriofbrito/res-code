# res-code — Technical Specification

**Status:** Draft v0.1
**Date:** 2026-12-10
**Derived from:** `spec/spec-draft.md`

## 1. Summary

`res-code` orchestrates chaos experiments. It accepts an experiment request over HTTP,
persists it in PostgreSQL, and asynchronously reconciles it by creating the experiment
in LitmusChaos through its GraphQL API.

The product is distributed as **one Go binary** with two run modes:

| Run mode | Command | Role |
|---|---|---|
| Server | `res-code server` | Exposes `POST /experiments`, persists requests as `PENDING` |
| Conciliator | `res-code conciliator` | Polls the database, claims one row at a time, calls Litmus |

Schema migrations are managed by Liquibase (see §5.4); they are not part of the binary.

## 2. Goals and non-goals

### Goals

- Accept an experiment specification through a single HTTP endpoint.
- Durable, at-least-once reconciliation: no accepted request is silently lost.
- Safe horizontal scaling: any number of conciliator instances may run concurrently
  without two live instances reconciling the same row.
- Record a terminal outcome for every claimed experiment; failures are visible in logs.
- Deterministic, testable rendering of Litmus manifests from a simplified model.

### Non-goals (v1)

- Querying experiment status over HTTP (no `GET` endpoint).
- Cancelling or deleting experiments.
- Scheduling experiments (cron, start time).
- Authentication/authorization of the HTTP API.
- Metrics endpoint (logs only; see §8).
- Multi-tenancy.
- Supporting multiple LitmusChaos versions simultaneously.

## 3. Architecture

### 3.1 Components

```mermaid
flowchart LR
    Client -->|POST /experiments| Server[res-code server]
    Server -->|INSERT status=PENDING| DB[(PostgreSQL)]
    Conciliator[res-code conciliator] -->|claim FOR UPDATE SKIP LOCKED| DB
    Conciliator -->|render YAML + GraphQL mutation| Litmus[Litmus GraphQL API]
    Conciliator -->|UPDATE status| DB
```

- **Server** is stateless. Multiple replicas are safe.
- **Conciliator** instances coordinate exclusively through the database row lock;
  there is no inter-instance messaging.
- **PostgreSQL** is the single source of truth.
- **Litmus** is an external dependency accessed over HTTP(S) GraphQL.

### 3.2 Repository layout

```
cmd/res-code/            main + subcommands (server, conciliator)
internal/api/            HTTP handler, request model, validation
internal/store/          PostgreSQL access and claim query
internal/reconcile/      polling loop, state transitions, error classification
internal/litmus/         YAML renderer, GraphQL client, response parsing
internal/config/         configuration loading and validation
migrations/              Liquibase changelog and SQL
spec/                    this specification
```

## 4. Server application

### 4.1 Endpoint

```
POST /experiments
Content-Type: application/json
```

`GET /healthz` is the health check route. Request bodies to `POST /experiments` are limited to **1 MiB**.

### 4.2 Request model

```json
{
  "name": "busybox-pod-delete",
  "description": "Validates that busybox survives pod deletion",
  "target": {
    "namespace": "busybox",
    "kind": "deployment",
    "labelSelector": [
      { "name": "app", "value": "busybox" }
    ],
    "container": "busybox"
  },
  "chaos": {
    "experiment": "pod-delete",
    "duration": "60s",
    "parameters": {
      "TOTAL_CHAOS_DURATION": "60",
      "PODS_AFFECTED_PERC": "100",
      "FORCE": "false"
    },
    "probe": [
      {
        "cmdProbe/inputs": {
          "command": "echo fake2",
          "comparator": {
            "criteria": "equal",
            "type": "string",
            "value": "fake2"
          }
        },
        "mode": "SOT",
        "name": "fake2",
        "runProperties": {
          "interval": "3s",
          "probeTimeout": "3s"
        },
        "type": "cmdProbe"
      }
    ]
  },
  "labels": {
    "team": "payments",
    "env": "staging"
  }
}
```

The canonical example is kept in `spec/examples/pod-delete/res-code-definition.json`.

| Field | Type | Required | Validation |
|---|---|---|---|
| `name` | string | yes | 1–63 chars, DNS-1123 label (`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`) |
| `description` | string | no | ≤ 1024 chars |
| `target.namespace` | string | yes | DNS-1123 label |
| `target.kind` | string | no | One of `Deployment`, `StatefulSet`, `DaemonSet`, `Pod` (case-insensitive, normalized). Default `Deployment` |
| `target.labelSelector` | array\<LabelSelectorEntry\> | yes | Exactly one entry for now (multiple entries reserved for future support). Each entry has `name` (valid Kubernetes label key) and `value` (non-empty valid label value); rendered as `name=value` in `applabel` |
| `target.container` | string | no | ≤ 253 chars |
| `chaos.experiment` | string | yes | Must be in the configured allowlist |
| `chaos.duration` | string | yes | Go duration, `1s`–`24h`; rendered as `TOTAL_CHAOS_DURATION` in seconds |
| `chaos.parameters` | object<string,string> | no | Max 50 entries; keys `^[A-Z][A-Z0-9_]{0,63}$`; values ≤ 1024 chars. If `TOTAL_CHAOS_DURATION` is present it must equal the seconds value of `chaos.duration`; it is emitted only once |
| `chaos.probe` | array\<Probe\> | no | Max 10 probes; names unique; see §4.2.1 |
| `labels` | object<string,string> | no | Max 20 entries; Kubernetes label syntax; keys prefixed `res-code.io/` are reserved, except `res-code.io/reconcile-delay` |

Decoding is strict: unknown fields are rejected (`400`).

`res-code.io/reconcile-delay` is the only allowed reserved label. Its value is a
Go duration from `1s` to `10s`. The conciliator sleeps for that long while it
holds the claim lock, before calling Litmus. The label is stored in `spec` and
is not rendered into the manifest or sent as a Litmus tag. The delay plus
`LITMUS_TIMEOUT` must stay under `RECONCILE_TIMEOUT`.

#### 4.2.1 Probe model

Each entry in `chaos.probe` mirrors a Litmus probe definition and is rendered verbatim
into the ChaosEngine's `spec.experiments[].spec.probe`.

| Field | Type | Required | Validation |
|---|---|---|---|
| `name` | string | yes | 1–63 chars, DNS-1123 label; unique within `chaos.probe` |
| `type` | string | yes | One of `cmdProbe`, `httpProbe`, `k8sProbe`, `promProbe` (pinned to the Litmus version) |
| `mode` | string | yes | One of `SOT`, `EOT`, `Edge`, `Continuous`, `OnChaos` |
| `<type>/inputs` | object | yes | Key must equal `<type>/inputs` (exactly one `*/inputs` key); ≤ 8 KiB; validated against the pinned Litmus schema |
| `runProperties` | object | yes | `probeTimeout` required; `interval` and `initialDelay` optional duration strings (≤ 1h); `retry` optional non-negative integer |

For `cmdProbe`, `command` (non-empty string) and `comparator` (`type`, `criteria`,
`value`) are required. Other probe types follow the pinned Litmus schema; their inputs
are validated structurally and rendered verbatim.

### 4.3 Responses

| Status | Condition | Body |
|---|---|---|
| `202 Accepted` | Row inserted, or an existing `RECONCILED` or `FAILED` row updated and set back to `PENDING` | `{"id":"<uuid>","status":"PENDING","created_at":"<rfc3339>"}` |
| `400 Bad Request` | Malformed JSON, unknown field, or validation failure | `{"error":"<message>","field":"<path, when applicable>"}` |
| `409 Conflict` | An existing row with this `name` is `PENDING` and not locked | `{"error":"experiment is pending","field":"name"}` |
| `423 Locked` | The existing row is locked | `{"error":"experiment is locked","field":"name"}` |
| `413 Content Too Large` | Body > 1 MiB | `{"error":"request body exceeds 1 MiB"}` |
| `415 Unsupported Media Type` | `Content-Type` is not `application/json` | `{"error":"content type must be application/json"}` |
| `503 Service Unavailable` | PostgreSQL unavailable | `{"error":"storage unavailable"}` |
| `500 Internal Server Error` | Unexpected failure | `{"error":"internal error"}` |

### 4.4 HTTP server settings

- Read header timeout 5s, read timeout 10s, write timeout 10s, idle timeout 60s.
- Graceful shutdown on `SIGTERM`/`SIGINT` with configurable grace period (default 30s).

## 5. Persistence

### 5.1 Schema

```sql
CREATE TYPE experiment_status AS ENUM ('PENDING', 'RECONCILED', 'FAILED');

CREATE TABLE experiments (
    id              UUID PRIMARY KEY,
    name            TEXT NOT NULL,
    spec            JSONB NOT NULL,
    status          experiment_status NOT NULL DEFAULT 'PENDING',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX experiments_claimable_idx
    ON experiments (created_at)
    WHERE status = 'PENDING';

CREATE UNIQUE INDEX experiments_name_unique ON experiments (name);
```

Notes:

- `name` is unique. `migrations/0003_unique_experiment_name.sql` keeps the row
  with the greatest `created_at` for each existing name, breaking ties by the
  greatest `id`, and deletes the others. Litmus experiments for the deleted ids
  are left in place.
- `spec` stores the validated request model verbatim (canonical JSON).
- `updated_at` records the last state change (set when the row is reconciled or
  re-queued).
- Row ownership during reconciliation comes from the open transaction's `FOR UPDATE`
  lock, not from a lease column.
- Failure details and the rendered manifest are not persisted; they are logged (§8).

### 5.2 State machine

```mermaid
stateDiagram-v2
    [*] --> PENDING: POST /experiments, new name
    PENDING --> RECONCILED: Litmus accepted, committed
    PENDING --> FAILED: Litmus error, committed
    PENDING --> PENDING: crash or rollback (row remains claimable)
    RECONCILED --> PENDING: POST same name, row not locked
    FAILED --> PENDING: POST same name, row not locked
```

`RECONCILED` and `FAILED` are terminal for the conciliator. It does not retry
them. A later `POST` of the same name returns that row to `PENDING` unless the
row is locked. A `POST` while the row is `PENDING` and not locked is rejected.
A locked row is rejected without waiting.

### 5.3 Claim and reconcile transaction

Each conciliator iteration handles **at most one** row inside a single database
transaction that stays open across the Litmus call:

```sql
BEGIN;  -- READ COMMITTED

SELECT id, name, spec
FROM experiments
WHERE status = 'PENDING'
ORDER BY created_at
LIMIT 1
FOR UPDATE SKIP LOCKED;
-- no row: ROLLBACK (or COMMIT), sleep POLL_INTERVAL, continue

-- render the manifest and call the Litmus GraphQL API here

UPDATE experiments
SET status     = $2,          -- 'RECONCILED' | 'FAILED'
    updated_at = now()
WHERE id = $1;

COMMIT;
```

- The `SELECT` and `UPDATE` are **separate statements**; there is no combined
  CTE/UPDATE and no intermediate claim update.
- `LIMIT 1` and `FOR UPDATE SKIP LOCKED` are mandatory.
- The row lock is held for the whole transaction, including the external Litmus call.
  Other conciliator instances running the same query skip the locked row and move to
  the next candidate.
- On Litmus success the `UPDATE` sets `RECONCILED`; on failure it sets `FAILED`. In
  both cases the transaction is committed so the outcome is durable.
- If the process crashes, the context expires, or the transaction is rolled back
  before `COMMIT`, the row remains `PENDING` and is available to another instance.
  No lease bookkeeping is needed.
- A connection and its locks are held for up to `RECONCILE_TIMEOUT`; size
  `DB_MAX_CONNS` accordingly, and ensure any server-side
  `idle_in_transaction_session_timeout` exceeds `LITMUS_TIMEOUT`.

### 5.4 Migrations

- Schema migrations are owned by Liquibase; the changelog lives in `migrations/` at the
  repository root.
- The migration image (`Dockerfile.migrations`) runs Liquibase `update`. Docker Compose
  runs it after PostgreSQL becomes healthy, and the Helm chart runs it as a Kubernetes
  `Job`. The Deployments use a `wait-for-schema` init container so they start only after
  the changelog has been applied.
- Liquibase's `DATABASECHANGELOGLOCK` serializes concurrent runners.
- The initial changeset adopts a database created by the previous Go migrator: when the
  `experiments` table already exists, Liquibase records the changeset as `MARK_RAN`.
- The Go binary does not run migrations and does not check the schema at startup.

## 6. Conciliator application

### 6.1 Loop

```
loop:
    BEGIN
    SELECT one PENDING row FOR UPDATE SKIP LOCKED (§5.3)
    if no row: ROLLBACK; sleep POLL_INTERVAL with jitter; continue
    render Litmus manifest from spec
    call Litmus GraphQL API (single attempt, bounded by LITMUS_TIMEOUT)
    UPDATE status to RECONCILED or FAILED
    COMMIT
```

- Default poll interval: 2s, with ±20% jitter to avoid thundering herds.
- One claim/processing loop per process by default; multiple processes are supported.
- `RECONCILE_TIMEOUT` bounds the whole transaction and must be greater than
  `LITMUS_TIMEOUT`; validated at startup.

### 6.2 Manifest rendering

The conciliator renders the Litmus manifest from the stored spec using a
version-pinned template (Go `text/template`, no user-supplied templates). The rendered
document is the Litmus Argo `Workflow` shown in
`spec/examples/pod-delete/litmus-definition.yaml`; the `ChaosEngine` it embeds is the
shape illustrated below. The target LitmusChaos release is pinned in the repository;
upgrading it requires updating the template and its golden files.

Resource name derivation: sanitize `name` to DNS-1123 and truncate to 63
characters. No id suffix is appended. A name that is already a DNS-1123 label is
used unchanged, so a later reconcile can find the same Litmus experiment by name.

`TOTAL_CHAOS_DURATION` is emitted exactly once, derived from `chaos.duration`; if the
request also lists it in `chaos.parameters`, the values must match (validated at the
API) and the parameter map entry is skipped. Entries in `chaos.probe` are rendered
verbatim under `spec.experiments[].spec.probe`.

Illustrative render of the embedded `ChaosEngine` for
`spec/examples/pod-delete/res-code-definition.json` (exact fields pinned to the
deployed Litmus version):

```yaml
apiVersion: litmuschaos.io/v1alpha1
kind: ChaosEngine
metadata:
  name: busybox-pod-delete
  namespace: busybox
  labels:
    app.kubernetes.io/managed-by: res-code
    res-code.io/experiment-id: 0f1e2d3c-...
    team: payments
    env: staging
spec:
  engineState: active
  chaosServiceAccount: litmus-admin
  appinfo:
    appns: busybox
    applabel: "app=busybox"
    appkind: deployment
  experiments:
    - name: pod-delete
      spec:
        components:
          env:
            - name: TOTAL_CHAOS_DURATION
              value: "60"
            - name: PODS_AFFECTED_PERC
              value: "100"
            - name: FORCE
              value: "false"
        probe:
          - name: fake2
            type: cmdProbe
            mode: SOT
            cmdProbe/inputs:
              command: echo fake2
              comparator:
                criteria: equal
                type: string
                value: fake2
            runProperties:
              interval: 3s
              probeTimeout: 3s
```

The rendered manifest is not persisted; it is logged at `debug` level.

The full Litmus definition corresponding to
`spec/examples/pod-delete/res-code-definition.json` — an Argo `Workflow` that embeds
the generated `ChaosEngine` — is kept in
`spec/examples/pod-delete/litmus-definition.yaml` and serves as the reference for the
manifest shape and probe schema.

### 6.3 Litmus GraphQL client

The reference call is `spec/examples/pod-delete/litmus-request.sh`; it defines the
endpoint, headers, authentication, GraphQL operation, and variables the client must
reproduce.

- HTTP `POST` to `LITMUS_ENDPOINT` (the reference uses `/api/query`) with
  `Content-Type: application/json` and `Authorization: Bearer <access token>`.
- Body is a GraphQL request with `operationName: "saveChaosExperiment"`, a `query`,
  and variables:
  - `projectID` — from `LITMUS_PROJECT_ID`.
  - `request` — object containing:
    - `id` — a Litmus experiment id, not the res-code row UUID. Before saving, the
      conciliator lists experiments by name. If a non-removed experiment with that
      name exists, `id` is that experiment's id and the call updates it. Otherwise
      `id` is a new random UUID and the call creates it. Reusing a deleted
      experiment's id fails on Litmus 3.30, which is why a missing name gets a new
      id. The manifest's `workflow_id` label and the ChaosEngine label
      `res-code.io/experiment-id` remain the res-code row UUID.
    - `name` — the resource name (§6.2), with no id suffix; it must match the
      manifest's `metadata.name`, which Litmus validates when saving.
    - `description`, `tags`.
    - `infraID` — from `LITMUS_INFRA_ID`.
    - `manifest` — the full Litmus Argo `Workflow` manifest serialized as a JSON
      **string** (not YAML). The reference manifest is
      `spec/examples/pod-delete/litmus-definition.yaml`.
- Authentication: either a static access token (`Authorization: Bearer <token>`) or
  username/password login against the Litmus auth service. The token is cached and
  never logged.
- The success/error response shape is version specific and isolated behind a
  `litmus.Client` interface. It is recorded as a fixture in
  `internal/litmus/testdata/` and covered by tests (see §13, Open item 1).
- Request timeout: `LITMUS_TIMEOUT` (default 15s), including rendering pass-through.

### 6.4 Outcome handling

On success (HTTP 2xx with no GraphQL `errors`):

```
status = 'RECONCILED', updated_at = now()
```

The experiment UUID used in the request is logged.

Any Litmus failure transitions the row to `FAILED`, logs the error, and commits:

| Condition | Log severity |
|---|---|
| DNS/TCP/TLS error, Litmus HTTP timeout, HTTP 429, HTTP 5xx | warn |
| HTTP 401/403 or GraphQL auth error (after one token refresh/login retry) | error |
| HTTP 400, GraphQL validation/parse errors | error |
| HTTP 2xx with GraphQL `errors` | error |
| Unexpected internal error | error |

Both outcomes are persisted by the single `UPDATE` in §5.3 and committed. A failure is
still a committed terminal state; the error itself is only in the logs. If the
transaction context expires (`RECONCILE_TIMEOUT`) or the process dies, no `UPDATE` is
committed and the row stays `PENDING` (§5.3).

Failed experiments are not retried automatically. Re-submitting the same name
updates that row when it is `RECONCILED` or `FAILED` and not locked, then calls
`saveChaosExperiment`. If Litmus still has a non-removed experiment with that
name, the call uses that experiment's id and updates it. If Litmus has no such
experiment — it was never created, or it was deleted — the call uses a new
random UUID and creates it. The res-code row UUID is not sent as the Litmus id.
Re-submitting a `PENDING` name is rejected. Operators use the logged error to
decide whether to re-submit a failed experiment. A single in-call token
refresh/login retry is allowed and does not require persisted state.

### 6.5 Crash consistency

- The transaction commits only after the Litmus call and the final `UPDATE`. A crash
  before `COMMIT` rolls the transaction back, so the row stays `PENDING` and is
  processed again by another instance.
- A crash after Litmus accepted the experiment but before `COMMIT` retries the
  row. The name-scoped lookup finds the experiment created by the crashed attempt
  and updates it instead of creating a duplicate.
- At-least-once semantics are explicitly accepted; exactly-once is not promised.

### 6.6 Shutdown

- On `SIGTERM`, stop starting new transactions.
- Allow the in-flight transaction to finish (including `COMMIT`), up to
  `SHUTDOWN_GRACE` (default 30s).
- If it does not finish, cancel the context; the transaction rolls back and the row
  remains `PENDING` for another instance.

### 6.7 Health check

The conciliator serves `GET /healthz` on `HEALTH_ADDR` (default `:8081`),
returning `200 OK` with `{"status":"ok"}`.

## 7. Configuration

Loaded from environment variables (flags may override operational settings).
Invalid configuration fails startup with a clear message.

| Variable | Required | Default | Description |
|---|---|---|---|
| `DATABASE_URL` | yes | — | PostgreSQL DSN |
| `DB_MAX_CONNS` | no | `10` | Connection pool size |
| `HTTP_ADDR` | no | `:8080` | Server listen address (also serves `GET /healthz`) |
| `HEALTH_ADDR` | no | `:8081` | Conciliator health check listen address |
| `LOG_LEVEL` | no | `info` | `debug`, `info`, `warn`, `error` |
| `POLL_INTERVAL` | no | `2s` | Conciliator idle poll interval |
| `RECONCILE_TIMEOUT` | no | `30s` | Bound for the whole claim/reconcile transaction; must exceed `LITMUS_TIMEOUT` |
| `SHUTDOWN_GRACE` | no | `30s` | Graceful shutdown window |
| `LITMUS_ENDPOINT` | yes | — | GraphQL URL, e.g. `http://litmusportal-server-service:8080/api/query`; local development uses `http://localhost:8185/api/query` (§7.1) |
| `LITMUS_AUTH_MODE` | no | `static_token` | `static_token` or `password` |
| `LITMUS_ACCESS_TOKEN` | cond. | — | Required when `LITMUS_AUTH_MODE=static_token` |
| `LITMUS_AUTH_ENDPOINT` | cond. | — | Login URL, required when `LITMUS_AUTH_MODE=password` |
| `LITMUS_USERNAME` / `LITMUS_PASSWORD` | cond. | — | Required when `LITMUS_AUTH_MODE=password` |
| `LITMUS_PROJECT_ID` | yes | — | Litmus project identifier |
| `LITMUS_INFRA_ID` | yes | — | Litmus infrastructure ID; sent as `request.infraID` |
| `LITMUS_CHAOS_SERVICE_ACCOUNT` | no | `litmus-admin` | Service account used in the manifest |
| `LITMUS_TIMEOUT` | no | `15s` | Per-reconcile HTTP timeout |
| `LITMUS_ALLOWED_EXPERIMENTS` | no | `pod-delete,pod-cpu-hog,pod-memory-hog,network-loss` | Comma-separated allowlist for `chaos.experiment` |

Secrets (`DATABASE_URL`, tokens, passwords) come from Kubernetes Secrets or the
environment and are never logged.

### 7.1 Local environment

For local development, Litmus runs on the developer machine and PostgreSQL is started
with the repository's `docker-compose.yml`. Litmus access information is kept in
`.env.local` at the repository root:

- `LITMUS_ENDPOINT=http://localhost:8185/api/query`
- `LITMUS_AUTH_MODE=static_token`
- `LITMUS_ACCESS_TOKEN=<local Litmus bearer token>`

Every locally started `res-code` process (`server`, `conciliator`) **must**
run with this file as its environment:

```bash
set -a
. ./.env.local
set +a
go run ./cmd/res-code server
```

`docker compose up -d` builds the migration image from `Dockerfile.migrations` and runs
the `migrations` (Liquibase) container after PostgreSQL becomes healthy. Wait for it to
exit before starting a process.

`.env.local` also contains the local PostgreSQL DSN matching `docker-compose.yml`:

```bash
DATABASE_URL=postgres://res_code:res_code@localhost:5432/res_code?sslmode=disable
```

Required variables not defined there (for example `LITMUS_PROJECT_ID` and
`LITMUS_INFRA_ID`) must be supplied for the run.

`.env.local` contains a credential and must never be committed; it belongs in
`.gitignore`.

## 8. Observability

Structured JSON logs via `log/slog` to stdout. Required events:

| Event | Level | Fields |
|---|---|---|
| `request.received` | info | request_id, experiment_id |
| `request.rejected` | warn | request_id, reason, field |
| `experiment.claimed` | info | experiment_id |
| `experiment.reconciled` | info | experiment_id, duration_ms |
| `experiment.failed` | error | experiment_id, error |
| `litmus.request` | debug | experiment_id, endpoint, duration_ms, http_status |

Rules:

- Never log tokens, passwords, or full DATABASE_URL credentials.
- Errors are logged but not persisted; the log entry is the only failure record.
- A metrics endpoint is out of scope for v1; logs are the operational signal.

## 9. Security

- The HTTP API is unauthenticated in v1 (explicit non-goal). Deploy behind a private
  network policy or API gateway; do not expose it publicly.
- All database access uses parameterized queries.
- YAML rendering uses fixed templates and escapes user-provided values; user input
  never becomes template source.
- Rendered manifests are validated as YAML before transmission. The Litmus name
  is the sanitized experiment name; `name` is unique in res-code, and Litmus
  rejects a duplicate non-removed name.
- The conciliator only needs outbound access to PostgreSQL and Litmus.
- `.env.local` contains a local Litmus bearer token; it must be gitignored and never
  committed.

## 10. Deployment

- Two container images: the static Go application and the Liquibase migration image.
- **Server:** Kubernetes `Deployment` (replicas ≥ 2), `Service`, TCP liveness/readiness
  probes; `GET /healthz` is also exposed on `HTTP_ADDR`.
- **Conciliator:** Kubernetes `Deployment` (replicas ≥ 1, scale freely). No Service;
  serves `GET /healthz` on `HEALTH_ADDR`.
- **Migrations:** `Job` running the Liquibase migration image (`update`) against
  PostgreSQL. The Deployments use a `wait-for-schema` init container so they start after
  the changelog is applied. Liquibase serializes concurrent runners with
  `DATABASECHANGELOGLOCK`.
- Config via `ConfigMap`; secrets via `Secret`.
- PostgreSQL is an external managed dependency; the schema is owned by this service.

## 11. Testing requirements

- **Unit:** validation table tests (including probe validation); manifest rendering
  golden files; adapter error handling table.
- **Integration (PostgreSQL):** while one worker holds a row inside an open
  transaction, a concurrent worker skips it and claims the next row; rollback leaves
  the row `PENDING`; success and failure outcomes are committed.
- **Litmus adapter:** fake GraphQL server (`httptest`) asserting the outgoing request
  matches the reference in `spec/examples/pod-delete/litmus-request.sh`, covering
  success (2xx without GraphQL `errors`), 5xx, 429, timeout, auth error with refresh,
  GraphQL validation error, and malformed success response.
- **End-to-end (optional):** docker-compose with PostgreSQL, fake Litmus, one server,
  two conciliators; assert one reconciliation per request.
- Race detector enabled in CI (`go test -race ./...`).

## 12. Out of scope / future work

- `GET /experiments/{id}` status endpoint.
- Cancellation and deletion.
- Cron/scheduled experiments.
- Authentication, rate limiting, multi-tenancy.
- Metrics/Prometheus endpoint.
- Notifications/webhooks on reconciliation outcome.

## 13. Open items and assumptions

1. **Litmus GraphQL contract.** The request contract is pinned by
   `spec/examples/pod-delete/litmus-request.sh`: `saveChaosExperiment` mutation,
   Bearer auth, `projectID`/`request` variables, and a JSON-encoded `Workflow`
   manifest. Probe input schemas are version specific. The success/error response
   shape remains to be confirmed against the deployed Litmus release and is covered
   by fixtures in `internal/litmus/testdata/`.
2. **Project/infrastructure identifiers.** `LITMUS_PROJECT_ID` and `LITMUS_INFRA_ID`
   are assumed to come from configuration, not from each experiment request.
3. **Duplicate prevention.** `saveChaosExperiment` on Litmus 3.30 updates an
   experiment when its id exists and `is_removed` is false, and creates it
   otherwise. Saving a previously deleted id fails, so res-code does not reuse
   that id. It lists by name first: an existing experiment is updated with its
   Litmus id, and a missing name is created with a new random UUID.
4. **Service account.** `litmus-admin` (or the configured account) must already exist
   in each target namespace and have permission to run the requested experiment.
5. **Experiment definitions.** The Litmus `ChaosExperiment` CR for each allowlisted
   experiment is assumed to be installed in the target namespace; res-code creates the
   `ChaosEngine`, not the experiment definition itself.
6. **Retry semantics.** Automatic retries are not part of this design: failures are
   terminal until an operator re-submits the same name. Adding scheduled retries
   later requires reintroducing durable attempt bookkeeping (an attempts column,
   a next-attempt timestamp, or a separate table).
7. **Crash-loop protection.** Without an attempt counter, a row that repeatedly
   crashes the conciliator is retried indefinitely (poison message). Operators must
   intervene; adding a cap depends on the same bookkeeping as item 6.
