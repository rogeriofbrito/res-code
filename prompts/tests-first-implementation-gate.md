# Tests-first implementation gate

This prompt defines the work order. The feature specification is the rest of the user message and any other attached files. It defines what to change. If it conflicts with this gate on sequencing, this gate wins.

Do not touch the Go API, the store, Go tests, migrations, workflows, charts, or docs until the Karate diff is approved.

## 1. Change only the Karate suite

Edit only:

- feature files under `karate/raas-integration-tests/`
- Java helpers in that same tree

Do not edit anything else in this step. In particular, do not edit:

- `cmd/` or `internal/`, including `*_test.go`
- `migrations/` or `charts/`
- `.github/workflows/`
- `spec/`, `README.md`, `AGENTS.md`, `experiments/`, golden files, or examples

Update only the scenarios and helpers the feature specification names. Do not refactor unrelated features.

Assert the new contract. Remove or replace scenarios that assert behavior this change deletes. If a Java helper reads, writes, or selects a field the new contract drops, change that helper in this same step. Otherwise later runs still depend on the old shape.

Updated scenarios are expected to fail against the current server. That failure is correct. It is not a reason to change production code early, and not a reason to start the implementation so the suite can pass.

A red Karate run during this step is expected. Do not treat it as permission to leave this step.

## 2. Stop and ask

When the Karate diff is complete:

- Show the diff.
- State what each updated scenario now asserts.
- Ask for approval of that diff.
- Stop.

Do not implement in the same turn. Do not prepare production edits in advance. Wait for an explicit approval in a later message. A clarifying question, a partial comment, or "go on" without approving the Karate diff is not approval.

If no Karate change is required, say so and stop. Still wait for approval before implementing.

## 3. Implement only after approval

After the user approves the Karate diff, implement the feature specification: API, store, model, Go tests, migrations, workflows, charts, and docs, as that specification requires.

Follow `AGENTS.md`. Do not weaken its design invariants to make a test pass.

When the specification changes the schema:

- Do not edit a changeset that existing databases have already applied.
- Add a new SQL file and reference it from `migrations/changelog.yaml`.
- Bump the chart version and `appVersion`. The migration image tag defaults to `appVersion`, and the Helm Job reruns only when that tag changes.
- Update hardcoded image tags in the READMEs to match.

The new binary must tolerate a database that has not migrated yet, when the specification says so. An old binary need not work after the new changeset. The migration Job must run before the new API.

## 4. Verify before finishing

Do not finish until both succeed:

- `go test -race ./...`
- the full Karate suite, against a stack whose migrations include every changeset this change adds

Start that stack the way `AGENTS.md` describes. A skipped, partial, or unrun Karate suite is not done.

If Karate fails after implementation, fix the implementation or stop and ask. Do not edit the approved scenarios to match a bug unless the user agrees those scenarios were wrong.

Do not commit unless the user asks.
