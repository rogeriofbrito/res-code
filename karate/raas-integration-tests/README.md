# res-code integration tests

Karate tests for res-code.

## Prerequisites

- Java 17 and Maven.
- A running API, PostgreSQL, and conciliator with Litmus access.

Tests create real experiments and the conciliator submits them to Litmus. There is no cleanup endpoint, so use a non-production environment.

## Configuration

| Variable | Description |
|---|---|
| `DATABASE_URL` | PostgreSQL DSN used by the API and tests. |
| `LITMUS_ENDPOINT` | Full Litmus GraphQL URL, ending in `/api/query`. |
| `LITMUS_PROJECT_ID` | Litmus project ID. |
| `LITMUS_ACCESS_TOKEN` | Litmus bearer token. |

`baseUrl` is a JVM property, not an environment variable. It defaults to `http://localhost:8080`.

## Run

From this directory:

```bash
set -a; . ../../.env.local; set +a; mvn test
```

Override the API URL:

```bash
mvn test -DbaseUrl=http://192.168.0.1:3000
```
