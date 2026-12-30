Day-to-day operations · [简体中文](multi-replica.zh-CN.md)

# Multiple replicas on PostgreSQL

> This guide describes the source tree. "Verified bounds" lists what the repository acceptance suite asserts unless a line says otherwise; the other sections describe the code and the chart.

Tollarch defaults to one replica on SQLite. When you need more than one gateway replica, run all replicas against one shared PostgreSQL database. This page records the acceptance run, the exact bounds its tests assert, and how to deploy three replicas with Helm.

## Acceptance run setup

The repository includes an acceptance suite for three replicas sharing one PostgreSQL database:

- **Script:** [`scripts/multi-replica-acceptance.sh`](https://github.com/caoergou/tollarch/blob/main/scripts/multi-replica-acceptance.sh)
- **Tests:** [`internal/gateway/multi_replica_postgres_test.go`](https://github.com/caoergou/tollarch/blob/main/internal/gateway/multi_replica_postgres_test.go) and [`internal/gateway/multi_replica_crash_postgres_test.go`](https://github.com/caoergou/tollarch/blob/main/internal/gateway/multi_replica_crash_postgres_test.go)
- **Number of replicas:** 3 gateway instances sharing one database in `TestPostgresReplicaAcceptance` (running in one Go test process), plus a separate child OS process killed with `SIGKILL` and replaced alongside a sibling gateway in `TestPostgresReplicaCrashAcceptance`. The suite does not deploy a Kubernetes cluster.
- **PostgreSQL version:** `postgres:16-alpine` (PostgreSQL 16). The script prints the exact server version with `SHOW server_version` before running Go tests.
- **Load balancer behavior:** An in-test HTTP reverse proxy (`httputil.NewSingleHostReverseProxy`) spreads requests strictly round-robin across the 3 replicas and tags each reply with `X-Acceptance-Replica`.
  - **What this shows:** Requests do not require sticky load-balancer sessions for access, guardrail, or spend-limit consistency. Any replica can answer the next request.
  - **What this does not show:** The suite does not test TLS termination, reverse-proxy response buffering for SSE streams, health-check removal delay, connection draining during pod shutdown, or network partitions.
- **Simulated provider:** Local HTTP test servers (`httptest.Server`) speaking OpenAI Chat Completions (plus Anthropic Messages and Google Gemini token-counting endpoints in the token-counting tests) that count upstream calls and return fixed usage, simulated `cached_tokens`, or a partial SSE stream. The tests call no real provider and use no API key.

### Run the suite

CI runs this script in `.github/workflows/ci.yml` (`multi-replica` job). To run it locally, Docker and Go are required on the host:

```sh
bash scripts/multi-replica-acceptance.sh
```

The script starts a disposable `postgres:16-alpine` container bound to `127.0.0.1` on an ephemeral port and runs:

```sh
go test -count=1 -timeout=2m -v ./internal/gateway \
  -run '^TestPostgres(Replica((Crash)?Acceptance|Guardrail.*|CountTokensOffKindsTightening)|AdminProbesConfirmStoredPolicy)$'
```

- **Duration:** The script polls `pg_isready` up to 60 times with 0.25-second pauses, then asks PostgreSQL for its version and stops there if that query fails. On a shared machine it can then wait up to 20 minutes for its turn. The tests time out after 2 minutes, and the whole command, including compilation, after 10.
- **What is left behind:** The script's `EXIT` trap removes the PostgreSQL container and its anonymous volume (`docker rm -f -v`). The crash test places its child process temporary directory under Go's `t.TempDir()`. On Linux, `Ctrl-C` takes effect only after the whole `go test` command ends; the script then removes the container.

## Verified bounds

Unless a line says otherwise, the suite asserts every bound below.

### Access changes

After one write on one replica that withdraws a model grant, disables a service account, or revokes a personal key, **every replica refuses the caller on the next request** with 0 provider calls (`403` for grant withdrawal, `401` for service account disable and key revocation). The test calls all 3 replicas in sequence immediately after the write and asserts that all three refusals complete within 2 seconds.

**Basis:** On PostgreSQL, each request checks keys, service account status, and model grants directly against the database, without waiting for the 1.5-second revision poller.

### Guardrail policy changes and read failures

After tightening a guardrail policy (or turning a key kind back on for token counting), **every replica applies the stricter policy on the next request** (and before each retry attempt in token counting), refusing matching requests with `400` (`400 secret_detected` for secret blocks) and 0 provider calls.

**Basis:** On PostgreSQL, Tollarch confirms the stored guardrail policy from PostgreSQL before every guarded model attempt, native token count (`/v1/messages/count_tokens` and Gemini `:countTokens`), local token estimate, and administrator provider test. Requests that wait at the same time share a read, and no request gets the result of a read that began before it asked. Each request waits for at most **1 second**, which includes waiting for a database connection and for a read already in progress:

- If the read fails or the second ends, the saved policy is damaged, a policy this replica had already read is gone, or 3 consecutive reads overlap policy activations, the replica refuses the request with `503 guardrail_policy_unavailable` and makes no provider call. If PostgreSQL cannot be reached at all, the key check fails first with `503 ledger_unavailable` (covered by a separate repository test, `TestPostgresAwayDoesNotEndKeysOrSessions`, not by this suite). With no saved policy in the database, a replica that has not read one before uses the default policy (read from the code; this suite does not assert it).
- Healthy replicas continue serving (`200`) while one replica fails its policy read (`503`).
- A client disconnecting while the policy is being read does not record a policy failure and does not raise an alert. The read goes on for the other requests, and only its own result can do that.
- In the concurrent-change test (50 ms simulated policy reads, two waves of 40 concurrent requests after a policy save), all 80 requests succeed with 0 `503` refusals and no alert; after tightening to `block`, 20 of 20 matching requests return `400 secret_detected` with 0 provider calls.

- In the load test (`TestPostgresReplicaGuardrailReadsUnderLoad`, 2 replicas with 16 concurrent callers each, while one change after the other is saved on one of them), no caller gets a policy older than the last change saved before it asked, and there are fewer database reads than attempts. While nobody changes the policy, no attempt is refused for overlapping changes.
- In the slow-read test (`TestPostgresReplicaGuardrailAlertOfSlowReads`), each policy read takes 0.6 seconds and another process refuses requests too. The replica shows a guardrail alert as long as its own requests run out of time, and names the other process once its own refusals have ended.

When the policy is being changed at the same moment, a request can be refused with `503 guardrail_policy_unavailable` after three reads that each overlapped a change on the same replica. The load test logs how often that happens and sets no limit for it. The refusal has `X-Should-Retry: true`, so clients that follow the header send the request again, unless an earlier provider attempt of the same request rules that out.

A slow or overloaded PostgreSQL database can also cause `503 guardrail_policy_unavailable`. A build before this change kept checking requests against the last valid policy in memory, which could be out of date. See [Upgrade and backup](upgrade-and-backup.md#postgresql) and [API reference](../api.md#8-safety-guardrails).

### Spend limits under concurrency

With funds remaining for one request and 12 concurrent requests spread round-robin across 3 replicas, **1 request leaves and settles** (`200`, 1 provider call, 1 settled ledger row, 0 remaining holds) and **11 requests are refused** (`402 budget_exhausted`). The in-flight reservation amount and the settled charge match a 1-replica run on the same database.

### Restart during a streamed request

Killing one replica with `SIGKILL` after the first SSE chunk reaches the client leaves **1 ledger row** with `status: pending`, unknown charge (`microdollars: NULL`, `cost_pending: true`), and a **24-hour** hold in `quota_reservations`.

- Starting a replacement process immediately leaves the hold in place, and sibling replicas honor it (`402 budget_exhausted` when no extra budget remains).
- Once the 24-hour hold has expired and a replica starts (simulated in the test by backdating `created_at` past 24 hours and `expires_at` into the past), startup transitions that same ledger row to `status: unknown` with `error_code: settlement_interrupted`. The charge remains unknown, sibling replicas can spend again (`200`), and the provider received only **1** stream total.

### Per-process prompt-cache affinity

Sticky prompt-cache affinity lives in each replica's process memory (`internal/affinity`). The suite measures 12 sessions × 6 turns (72 requests) across 2 simulated routes for one public model:

- **1 replica:** per-process affinity reuses the sticky route on **60 / 72 (83.3%)** requests, and prompt-cache hits are **60 / 72 (83.3%)** (12 cold misses).
- **3 replicas (round-robin):** per-process affinity reuse drops to **36 / 72 (50.0%, 12 / 24 per replica)** because each process only remembers sessions it has already served. Both routes record hits and misses, reported `cached_tokens` matches the routes' hit counts, and cold misses are at least 12 (the exact 3-replica prompt-cache hit count is logged by the test rather than asserted as a single fixed number).

**No correctness claim depends on cache affinity.** Access checks, guardrails, spend limits, and ledger accounting do not rely on it.

## Limits not covered by this run

- **1.5-second poll.** Provider routes, fixed names, session pauses and member visibility refresh through `RevisionPoller`. If a poll fails, the replica keeps its last snapshot. A new name can take until the next successful poll to appear.
- **Existing fixed name.** On PostgreSQL a request also checks the cached binding’s revision. A mismatch triggers a refresh before route selection. If the binding changes again before dispatch, the request stops. Retry only when Tollarch says it is safe.
- **Guardrail reads need a fast database.** A request can wait for two policy reads in a row within its 1 second. Requests can be refused when the database takes more than half a second for this read, or more than a third of a second while a policy change is being saved on the same replica, because a read that overlaps the change runs again. Check PostgreSQL latency and connection capacity before running busy multi-replica workloads.
- **Guardrail alert of two blocked replicas.** They do not report each other in `other_process`, because the request records do not name the process that refused. The same goes for a replica that refuses a request at least every three seconds because its reads are slow; it still shows its own alert.
- **Out of scope:** Multi-region deployment, automatic failover of PostgreSQL itself, cross-replica shared cache affinity, and live Kubernetes cluster soak testing.

See [Known limitations](../known-limitations.md#deployment-and-operations) for the full list.

## Deploy three replicas with Helm

The chart defaults to 1 replica on SQLite (`values.yaml`). To deploy three replicas sharing one PostgreSQL database, create the release namespace first and put both the PostgreSQL Secret (`database.existingSecret`) and your site Secret (`existingSecret`) in that same namespace, then pass [`deploy/helm/tollarch/values-postgres-replicas.yaml`](https://github.com/caoergou/tollarch/blob/main/deploy/helm/tollarch/values-postgres-replicas.yaml) alongside your site values file (`publicURL`, `existingSecret`, `image.tag`, `ingress` or `httpRoute`):

```sh
kubectl create namespace tollarch --dry-run=client -o yaml | kubectl apply -f -
kubectl -n tollarch create secret generic tollarch-postgres \
  --from-literal=TOLLARCH_DATABASE_URL="postgres://tollarch:<password>@db.internal:5432/tollarch?sslmode=require"

helm upgrade --install tollarch deploy/helm/tollarch \
  -n tollarch --create-namespace \
  -f deploy/helm/tollarch/values-postgres-replicas.yaml \
  -f values-site.yaml
```

`values-postgres-replicas.yaml` sets the replica count and the shared database used in the acceptance suite. The Kubernetes settings below are checked only by rendering the chart:

- `replicaCount: 3` with `RollingUpdate` strategy
- `database.type: postgresql` with `database.existingSecret: tollarch-postgres` (`TOLLARCH_DATABASE_URL`)
- `persistence.enabled: false` (no SQLite `PersistentVolumeClaim` is created or mounted)
- `podDisruptionBudget`: `enabled: true`, `maxUnavailable: 1`
- `extraEnv.TOLLARCH_OPERATOR_SOCKET: /keys/operator.sock` for `tollarch-server keys` and `tollarch-server requests`
- Readiness probe `GET /readyz` (every 5s) and liveness probe `GET /healthz` (every 15s) from `templates/deployment.yaml`

On Kubernetes 1.30+, `values-postgres-replicas.yaml` also includes a commented `lifecycle.preStop.sleep.seconds: 10` option so load balancers stop sending new requests before shutdown begins. The gateway in default `all` role then waits up to `drainTimeoutSeconds` (default 15 s) for running requests and cancels the rest.

Do not combine this values file with `database.type=sqlite` or a single-writer volume: SQLite supports at most one gateway replica, and the chart rejects `replicaCount > 1` or `autoscaling.enabled=true` in SQLite mode. See the [Helm chart README](https://github.com/caoergou/tollarch/blob/main/deploy/helm/tollarch/README.md).

---

[← Upgrade and backup](upgrade-and-backup.md)

**Reference:** [Known limitations](../known-limitations.md) · [API reference](../api.md) · [Helm chart](https://github.com/caoergou/tollarch/blob/main/deploy/helm/tollarch/README.md)
