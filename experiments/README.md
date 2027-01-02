# Experiment repository

Each `*.yaml` or `*.yml` file in this directory is an experiment request with the
same shape as the JSON body of `POST /experiments`. Pushes to `main` that change
YAML files in this directory trigger the
[Apply experiments](../.github/workflows/apply-experiments.yaml) workflow. When a
push (including a merged pull request) adds a YAML file, the workflow converts it
to JSON and submits it to the API.

Only YAML files added by the push since the previous `main` commit are
submitted. Modifications to existing files are ignored.

`name` is the identity of one experiment. A later submission of an existing
name updates that experiment instead of creating another one. `pod-delete.yaml`,
`pod-delete-2.yaml`, and `pod-delete-3.yaml` all use `busybox-pod-delete`, so
they are the same experiment if submitted again.

## Example

```yaml
name: busybox-pod-delete
description: Validates that busybox survives pod deletion
target:
  namespace: busybox
  kind: deployment
  labelSelector:
    - name: app
      value: busybox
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
| `EXPERIMENTS_URL` | Full res-code API endpoint reachable over the tailnet, e.g. `http://res-code.<tailnet>.ts.net:8080/experiments`. Must be the res-code API `/experiments` endpoint, not the Litmus GraphQL `/api/query` endpoint |

Repository variables:

| Variable | Description |
|---|---|
| `TAILSCALE_TAGS` | Optional, comma-separated tags for the ephemeral CI node; defaults to `tag:ci` |

The workflow authenticates as an ephemeral Tailscale node, converts each added
file with `yq`, and submits it to the API. Existing files modified later are not
resubmitted. Re-running the workflow for a file that was already submitted creates
another experiment.
