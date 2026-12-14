# Experiment repository

Each `*.yaml` or `*.yml` file in this directory is an experiment request with the
same shape as the JSON body of `POST /experiments`. Pushes that change YAML files
in this directory trigger the
[Apply experiments](../.github/workflows/apply-experiments.yaml) workflow. When a
pushed commit contains a file that is not present on `main`, the workflow converts
it to JSON and submits it to the API.

Only files that exist in the pushed commit but are absent from `main` are
submitted. Modifications to files that already exist on `main` are ignored.

## Example

```yaml
name: busybox-pod-delete
description: Validates that busybox survives pod deletion
target:
  namespace: busybox
  kind: deployment
  label_selector: app=busybox
  container: busybox
chaos:
  experiment: pod-delete
  duration: 60s
  parameters:
    TOTAL_CHAOS_DURATION: "60"
    PODS_AFFECTED_PERC: "100"
    FORCE: "false"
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
        probeTimeout: 3s
        interval: 3s
labels:
  team: payments
  env: staging
```

The canonical JSON example is
[`spec/examples/pod-delete/res-code-definition.json`](../spec/examples/pod-delete/res-code-definition.json).

## Workflow configuration

Repository secrets:

| Secret | Description |
|---|---|
| `TAILSCALE_OAUTH_CLIENT_ID` | Tailscale OAuth client ID with `auth_keys` write scope |
| `TAILSCALE_OAUTH_SECRET` | Tailscale OAuth client secret |

Repository variables:

| Variable | Description |
|---|---|
| `EXPERIMENTS_URL` | Full API endpoint reachable over the tailnet, e.g. `http://res-code.<tailnet>.ts.net:8080/experiments` |
| `TAILSCALE_TAGS` | Optional, comma-separated tags for the ephemeral CI node; defaults to `tag:ci` |

The workflow authenticates as an ephemeral Tailscale node, converts each added
file with `yq`, and calls the API with a deterministic idempotency key derived
from the YAML file content. Re-running a workflow for the same file content
replays the original request instead of creating a duplicate experiment.
