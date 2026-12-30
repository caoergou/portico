# Tollarch Helm Chart

This chart deploys Tollarch (`selfhost` profile by default) on Kubernetes as a non-root, read-only root filesystem workload. It defaults to one replica on SQLite (`database.type: sqlite`) and includes [`values-postgres-replicas.yaml`](values-postgres-replicas.yaml) for three replicas sharing one PostgreSQL database (`database.type: postgresql`).

Production defaults in [`values.yaml`](values.yaml) ship **without** demo keys, wildcard model grants, or `mock-mcp` (`TestHelmDefaultValuesNoDemoCredentials`).

---

## 1. Prerequisites

- Kubernetes 1.26+ and Helm 3.12+
- An OIDC provider client configured with redirect URI `https://<PUBLIC_HOST>/auth/callback` (or set `oidc.enabled: false` to initialize via local admin `/setup`)
- A Kubernetes `Secret` holding required credentials (keep secrets out of Helm values files in Git)

Generate required secrets and create the Kubernetes `Secret` in the release namespace (`tollarch` below):

```sh
kubectl create namespace tollarch --dry-run=client -o yaml | kubectl apply -f -
kubectl -n tollarch create secret generic tollarch-secrets \
  --from-literal=TOLLARCH_PUBLIC_URL="https://ai.example.com" \
  --from-literal=TOLLARCH_OIDC_ISSUER="https://idp.example.com" \
  --from-literal=TOLLARCH_OIDC_CLIENT_ID="tollarch" \
  --from-literal=TOLLARCH_OIDC_CLIENT_SECRET="<oidc-client-secret>" \
  --from-literal=TOLLARCH_SESSION_SECRET="$(openssl rand -hex 32)" \
  --from-literal=TOLLARCH_CREDENTIAL_SEAL_KEY="$(openssl rand -base64 32)" \
  --from-literal=TOLLARCH_METRICS_TOKEN="$(openssl rand -hex 24)" \
  --from-literal=TOLLARCH_ADMIN_SUB="<your-oidc-sub>"
```

- `TOLLARCH_SESSION_SECRET` signs browser sessions (32+ random bytes).
- `TOLLARCH_CREDENTIAL_SEAL_KEY` encrypts upstream API keys stored in the portal Vault and authenticated outbound proxies (`HKDF-SHA256` keyring v2). Back this secret up separately from the PVC (`INV-06`).
- If you do not know `TOLLARCH_ADMIN_SUB` yet, omit it on first boot, sign in once, read `principal.user` from `https://<PUBLIC_HOST>/portal/api/me`, update the Secret, and roll the Deployment.

---

## 2. Install & Upgrade

### Single replica on SQLite (default)

Create a minimal `values-prod.yaml`:

```yaml
image:
  repository: ghcr.io/caoergou/tollarch
  tag: <release-tag>   # Pin a published release tag or digest in production

publicURL: "https://ai.example.com"
existingSecret: "tollarch-secrets"

# SQLite supports 1 replica (or 0 for maintenance).
replicaCount: 1
terminationGracePeriodSeconds: 120

persistence:
  enabled: true
  size: 5Gi
  # existingClaim: "tollarch-data"   # Optional: mount a pre-provisioned PVC

ingress:
  enabled: true
  className: nginx
  # Long-streaming SSE defaults (proxy-buffering: "off", proxy-read-timeout: "600")
  # are applied automatically when streamingDefaults is true (default).
  annotations:
    # Block external scraping of /metrics on the public ingress
    nginx.ingress.kubernetes.io/server-snippet: |
      location = /metrics { deny all; return 403; }
  host: ai.example.com
  tls:
    - secretName: ai-example-tls
      hosts: [ai.example.com]
```

Lint and install:

```sh
helm lint deploy/helm/tollarch
helm upgrade --install tollarch deploy/helm/tollarch \
  -n tollarch --create-namespace \
  -f values-prod.yaml
```

In `sqlite` mode (default), SQLite locks `/var/lib/tollarch` for one writer. The chart uses `Recreate` strategy and rejects `replicaCount > 1` and `autoscaling.enabled=true`.

### Several replicas on PostgreSQL

Create the release namespace first and create a separate Secret in that same namespace for the PostgreSQL connection string (the acceptance suite ran on 16). Both `tollarch-secrets` (`existingSecret`) and `tollarch-postgres` (`database.existingSecret`) need `-n tollarch`:

```sh
kubectl create namespace tollarch --dry-run=client -o yaml | kubectl apply -f -
kubectl -n tollarch create secret generic tollarch-postgres \
  --from-literal=TOLLARCH_DATABASE_URL="postgres://tollarch:<password>@db.internal:5432/tollarch?sslmode=require"
```

Install with [`values-postgres-replicas.yaml`](values-postgres-replicas.yaml) and your site file (`values-site.yaml` holding `image.tag`, `publicURL`, `existingSecret`, and `ingress` or `httpRoute`):

```sh
helm upgrade --install tollarch deploy/helm/tollarch \
  -n tollarch --create-namespace \
  -f deploy/helm/tollarch/values-postgres-replicas.yaml \
  -f values-site.yaml
```

`values-postgres-replicas.yaml` sets the replica count and the shared database used in the acceptance suite. The Kubernetes settings below are checked only by rendering the chart:

- `replicaCount: 3` with `RollingUpdate` strategy
- `database.type: postgresql` with `database.existingSecret: tollarch-postgres` (`TOLLARCH_DATABASE_URL`)
- `persistence.enabled: false` (no SQLite `PersistentVolumeClaim` is created or mounted; do not combine this file with `database.type: sqlite` or a single-writer volume)
- `podDisruptionBudget`: `enabled: true`, `maxUnavailable: 1`
- `extraEnv.TOLLARCH_OPERATOR_SOCKET: /keys/operator.sock` for `tollarch-server keys` and `tollarch-server requests`
- Readiness probe `GET /readyz` (every 5s) and liveness probe `GET /healthz` (every 15s), rendered by `templates/deployment.yaml`

On Kubernetes 1.30+, `values-postgres-replicas.yaml` also includes a commented `lifecycle.preStop.sleep.seconds: 10` option so load balancers stop sending new requests before shutdown begins. After the hook, the gateway waits up to 15 seconds by default and cancels any requests still running. For a 45-second wait, set `drainTimeoutSeconds: 45`. With a 10-second hook, keep the pod grace period above 55 seconds to allow time for shutdown.

What the acceptance suite in the repository (`scripts/multi-replica-acceptance.sh`, run by hand against 3 replicas on PostgreSQL 16) checks, and its limits:

- **Checked by the acceptance suite:** withdrawing a grant, disabling a service account, revoking a key, or tightening a guardrail policy takes effect on the next request across all three replicas with no upstream call. A failed or timed-out read of the guardrail policy, or a damaged policy, refuses the request (`503 guardrail_policy_unavailable`, 1-second read budget). Concurrent spend limits match a single-replica run. Killing one replica mid-stream leaves one `pending` ledger row with a 24-hour hold that recovers as `unknown` (`settlement_interrupted`) on startup after the hold expires.
- **Limits:** per-process prompt-cache affinity lives in each replica's memory (affinity reuse dropped from 60/72 to 36/72 under round-robin across three replicas; no correctness guarantee depends on it). Provider routes, fixed model names, session pauses, and member visibility still refresh on the 1.5-second poll interval. A request waits at most 1 second for the guardrail policy, so a slow or overloaded PostgreSQL database can cause `503 guardrail_policy_unavailable`. The suite runs three gateways in one Go test process (and a child process for crash recovery) rather than in a Kubernetes cluster; multi-region deployment and PostgreSQL failover are out of scope.

See the [multi-replica deployment guide](../../../docs/guide/multi-replica.md), [upgrade and backup](../../../docs/guide/upgrade-and-backup.md#postgresql), and [known limitations](../../../docs/known-limitations.md).

### Load signed packages and usage reports

This option is off by default. For a reader from [tollarch-plugins](https://github.com/caoergou/tollarch-plugins), prepare two resources in the release namespace. The chart creates neither of them.

1. Provision a dedicated filesystem PVC, here `tollarch-packages`. Put signed `<package-id>.tollarch.json` files at its root and usage reports in `reports/<source>.usage.json`. Use regular files up to 32 KiB each. The gateway mounts the entire claim read-only at `/etc/tollarch/extensions`. Keep it separate from the writable SQLite volume. For multiple replicas, choose storage that every gateway pod can mount at the same time.
2. Give the gateway read access. The defaults use UID `65532` and filesystem group `65532`. On the writer side, set group `65532` on the root, `reports/` and their files. Use mode `2750` for directories and `0640` for files, including each replacement. A separate collector can own `reports/` while only the publisher can change the packages. Keep reports private. Check the effective permissions if your storage driver manages group ownership.
3. Obtain the trusted publisher's **public** Ed25519 key as base64 text encoding the PKIX DER bytes. Save that text in `publisher.pub.b64`. Keep the private signing key outside the cluster. The command below reads the text directly and Kubernetes handles the Secret's own encoding.

   ```sh
   kubectl -n tollarch create secret generic tollarch-package-key \
     --from-file=TOLLARCH_EXTENSION_PUBLIC_KEY=publisher.pub.b64
   ```

Add the following to your release values file and run the same Helm upgrade command as above, keeping your other values files. Remove `TOLLARCH_EXTENSION_DIR` and `TOLLARCH_EXTENSION_PUBLIC_KEY` from `extraEnv` and `secretEnv` first. Installations that supply these variables themselves can keep doing so with this option off.

```yaml
extensions:
  enabled: true
  existingClaim: tollarch-packages
  existingSecret: tollarch-package-key
```

Open **Plugins** as an administrator. On the reader, open **Review and install** and **View signature details**. Check the signing key fingerprint, review the permissions and risks, acknowledge them and choose **Install**. Then select **Go to Usage and resets** and open **Connect report**. For `reports/team.usage.json`, enter `team` as the **Source name** and choose **Connect report**. Verify that the report shows the expected usage.

Refresh **Plugins** after replacing files on the claim. New files need no pod restart. Review changed packages before using the new version. If you change the public key in the same Secret, restart the gateway pods to refresh their environment. For the release above, run `kubectl -n tollarch rollout restart deployment/tollarch` and wait for `kubectl -n tollarch rollout status deployment/tollarch`.

| Symptom | What to check |
|---|---|
| Pod cannot start | Inspect pod events with `kubectl -n tollarch describe pod <pod-name>`. Check the claim, Secret and required key in that namespace. |
| **Plugins** reports an unusable key or a signature mismatch | Check the public key format and the package signer. A PEM file or the base64 of a PEM file will fail. |
| Directory unreadable, packages skipped or no packages found | Check the mounted root, names, file types and permissions. The root can have at most 512 entries. The gateway logs a reason such as `directory_unreadable` or `package_unreadable`. |
| Report unreadable | Check the source name, size and group permissions after the last write. A collector's mode `0600` excludes the gateway if the collector owns the file. |

---

## 3. Key Configuration Values

| Parameter | Default | Description |
|---|---|---|
| `image.tag` | `""` | Empty uses the chart `appVersion`: the release tag in a published chart, `dev` in this repository. To pin a digest, set `image.repository` to `<registry>/tollarch@sha256` and `image.tag` to the hex digest. |
| `replicaCount` | `1` | `0` or `1` in `sqlite` mode; any non-negative integer when `database.type=postgresql` (`values-postgres-replicas.yaml` sets `3`). |
| `database.type` | `sqlite` | Storage engine: `sqlite` (single-node PVC) or `postgresql` (shared database for one or more replicas). |
| `database.existingSecret` | `""` | Existing Secret containing the PostgreSQL DSN under `database.secretKey` (`TOLLARCH_DATABASE_URL`). |
| `database.url` | `""` | Inline PostgreSQL DSN (`postgres://...`); prefer `database.existingSecret` in production. |
| `oidc.enabled` | `true` | Set `false` to omit mandatory OIDC env requirements and initialize via local admin `/setup`. |
| `terminationGracePeriodSeconds` | `120` | Total time Kubernetes allows for the hook, request drain and shutdown. |
| `drainTimeoutSeconds` | `0` | Whole seconds to wait for running requests after the hook. Zero uses the role default (15 seconds for `all`). A positive value sets `-drain-timeout`. |
| `publicURL` | `""` | External HTTPS origin (`TOLLARCH_PUBLIC_URL`), used for OIDC callbacks and same-origin CSRF checks. |
| `existingSecret` | `""` | Name of an existing `Secret` injected via `envFrom` (`TOLLARCH_OIDC_*`, `TOLLARCH_SESSION_SECRET`, `TOLLARCH_CREDENTIAL_SEAL_KEY`, `TOLLARCH_ADMIN_SUB`, `TOLLARCH_METRICS_TOKEN`). |
| `secretEnv` | `{}` | Inline secret map (only for ephemeral testing; prefer `existingSecret` in production). |
| `extraPlugins` | `{}` | Additional YAML plugin manifests mounted read-only at `/etc/tollarch/extra-plugins`. |
| `extensions.enabled` | `false` | [Load signed packages and usage reports](#load-signed-packages-and-usage-reports) with both references below. |
| `extensions.existingClaim` | `""` | Existing package and report PVC mounted read-only at `/etc/tollarch/extensions`. |
| `extensions.existingSecret` | `""` | Existing Secret with the public key under `TOLLARCH_EXTENSION_PUBLIC_KEY`. |
| `persistence.enabled` | `true` | Mounts a PVC at `/var/lib/tollarch` storing `tollarch.db` in `sqlite` mode (ignored when `database.type=postgresql`). |
| `persistence.existingClaim` | `""` | Pre-existing PVC name to mount at `/var/lib/tollarch`; skips creating a new PVC when set. |
| `resources.limits.memory` | `256Mi` | Enough without video. A clip takes about ten times its size in memory while its request is on the way: with `256Mi`, two clips of 7 MiB at once end the process. If members send video, set `1Gi`, which held eight of them. The chart sets `GOMEMLIMIT` to 90% of this limit (given in `Mi`, `Gi`, `M` or `G`), so the gateway frees unused memory before it reaches the limit; `extraEnv.GOMEMLIMIT` overrides it. |
| `ingress.enabled` | `false` | Creates a `networking.k8s.io/v1` `Ingress` for the gateway service. |
| `ingress.streamingDefaults` | `true` | Adds Nginx SSE streaming annotations (`proxy-read-timeout: "600"`, `proxy-buffering: "off"`). Override individual keys in `ingress.annotations` or set `false` to disable. |
| `httpRoute.enabled` | `false` | Creates a Kubernetes Gateway API `gateway.networking.k8s.io/v1` `HTTPRoute` (`parentRefs`, `hostnames`, `rules`, `annotations`). |
| `podDisruptionBudget.enabled` | `false` | Creates a `policy/v1` `PodDisruptionBudget` (`minAvailable` or `maxUnavailable`; defaults to `minAvailable: 1` when neither is set; `values-postgres-replicas.yaml` sets `maxUnavailable: 1`). |
| `autoscaling.enabled` | `false` | `autoscaling/v2` `HorizontalPodAutoscaler` toggle; enabled for `database.type=postgresql` and rejected in SQLite single-writer mode. |
| `topologySpreadConstraints` | `[]` | Pod topology spread constraints rendered onto the Deployment Pod spec when non-empty. |
| `metrics.serviceMonitor.enabled` | `false` | Creates a Prometheus Operator `ServiceMonitor`; set `metrics.serviceMonitor.bearerTokenSecret` to match `TOLLARCH_METRICS_TOKEN`. |
| `mockMcp.enabled` | `false` | Deploys the demo `mock-mcp` side workload (keep `false` in production). |
