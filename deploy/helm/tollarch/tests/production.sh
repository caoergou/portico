#!/bin/sh
# Verify HELM1b production chart templates offline.
set -eu
chart=$(CDPATH= cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

assert_contains() {
    file=$1
    pattern=$2
    msg=$3
    if ! grep -Fq -- "$pattern" "$file"; then
        echo "FAIL: $msg (missing: $pattern)" >&2
        exit 1
    fi
}

assert_not_contains() {
    file=$1
    pattern=$2
    msg=$3
    if grep -Fq -- "$pattern" "$file"; then
        echo "FAIL: $msg (unexpected: $pattern)" >&2
        exit 1
    fi
}

render_notes() {
    out=$1
    shift
    if [ ! -d "$tmp/notes-chart" ]; then
        cp -R "$chart" "$tmp/notes-chart"
        cp "$tmp/notes-chart/templates/NOTES.txt" "$tmp/notes-chart/notes.tmpl"
        cat >"$tmp/notes-chart/templates/notes-render.yaml" <<'EOF'
apiVersion: v1
kind: ConfigMap
metadata:
  name: notes-render
data:
  notes: |
{{ tpl (.Files.Get "notes.tmpl") . | indent 4 }}
EOF
    fi
    helm template demo "$tmp/notes-chart" --show-only templates/notes-render.yaml "$@" >"$out"
}

# 1. Default render: lint, grace period, PVC created, security defaults, optional resources off.
helm lint "$chart" >"$tmp/lint" || { cat "$tmp/lint" >&2; exit 1; }
helm template demo "$chart" >"$tmp/default.yaml"
assert_contains "$tmp/default.yaml" "terminationGracePeriodSeconds: 120" "default terminationGracePeriodSeconds"
assert_contains "$tmp/default.yaml" "kind: PersistentVolumeClaim" "default creates PVC"
assert_contains "$tmp/default.yaml" "claimName: demo-tollarch" "default mounts chart PVC"
assert_contains "$tmp/default.yaml" "readOnlyRootFilesystem: true" "security default readOnlyRootFilesystem"
assert_contains "$tmp/default.yaml" "runAsNonRoot: true" "security default runAsNonRoot"
assert_contains "$tmp/default.yaml" "path: /readyz" "readinessProbe /readyz"
assert_contains "$tmp/default.yaml" "path: /healthz" "livenessProbe /healthz"
assert_contains "$tmp/default.yaml" "checksum/config:" "checksum/config annotation"
assert_contains "$tmp/default.yaml" '{ name: GOMEMLIMIT, value: "241591910" }' "GOMEMLIMIT is 90% of 256Mi"
assert_not_contains "$tmp/default.yaml" "kind: Ingress" "Ingress disabled by default"
assert_not_contains "$tmp/default.yaml" "kind: HTTPRoute" "HTTPRoute disabled by default"
assert_not_contains "$tmp/default.yaml" "kind: PodDisruptionBudget" "PDB disabled by default"
assert_not_contains "$tmp/default.yaml" "kind: HorizontalPodAutoscaler" "HPA disabled by default"
assert_not_contains "$tmp/default.yaml" "topologySpreadConstraints:" "topologySpreadConstraints omitted when empty"
assert_not_contains "$tmp/default.yaml" "lifecycle:" "lifecycle omitted when empty"

# Keep the server role's default until the operator supplies a drain time.
assert_contains "$tmp/default.yaml" 'args: ["serve"]' "default drain time"
helm template demo "$chart" --set drainTimeoutSeconds=45 >"$tmp/drain.yaml"
assert_contains "$tmp/drain.yaml" 'args: ["serve", "-drain-timeout=45s"]' "custom drain time"
helm template demo "$chart" --set-string drainTimeoutSeconds=0 >"$tmp/zero.yaml"
assert_contains "$tmp/zero.yaml" 'args: ["serve"]' "zero selects the role default"
for bad in -5 1.5 60s 9223372037 nope; do
    if helm template demo "$chart" --set-string drainTimeoutSeconds="$bad" >"$tmp/bad.yaml" 2>"$tmp/bad.err"; then
        echo "FAIL: accepted drainTimeoutSeconds=$bad" >&2
        exit 1
    fi
    assert_contains "$tmp/bad.err" 'drainTimeoutSeconds' "diagnostic for invalid drain time"
done

# 2. Custom terminationGracePeriodSeconds and topologySpreadConstraints.
helm template demo "$chart" \
    --set terminationGracePeriodSeconds=180 \
    --set 'topologySpreadConstraints[0].maxSkew=1' \
    --set 'topologySpreadConstraints[0].topologyKey=topology.kubernetes.io/zone' \
    --set 'topologySpreadConstraints[0].whenUnsatisfiable=ScheduleAnyway' \
    >"$tmp/topology.yaml"
assert_contains "$tmp/topology.yaml" "terminationGracePeriodSeconds: 180" "custom terminationGracePeriodSeconds"
assert_contains "$tmp/topology.yaml" "topologySpreadConstraints:" "topologySpreadConstraints rendered"
assert_contains "$tmp/topology.yaml" "topologyKey: topology.kubernetes.io/zone" "topologyKey rendered"

helm template demo "$chart" \
    --set lifecycle.preStop.sleep.seconds=5 \
    >"$tmp/lifecycle.yaml"
assert_contains "$tmp/lifecycle.yaml" "lifecycle:" "lifecycle rendered"
assert_contains "$tmp/lifecycle.yaml" "preStop:" "preStop hook rendered"
assert_contains "$tmp/lifecycle.yaml" "seconds: 5" "preStop sleep seconds rendered"

# GOMEMLIMIT follows the limit, leaves a value of the operator alone, and is absent without a limit.
helm template demo "$chart" --set resources.limits.memory=1.5Gi >"$tmp/memory-gi.yaml"
assert_contains "$tmp/memory-gi.yaml" '{ name: GOMEMLIMIT, value: "1449551462" }' "GOMEMLIMIT is 90% of 1.5Gi"
helm template demo "$chart" --set extraEnv.GOMEMLIMIT=200MiB >"$tmp/memory-own.yaml"
assert_contains "$tmp/memory-own.yaml" '{ name: GOMEMLIMIT, value: "200MiB" }' "extraEnv sets GOMEMLIMIT"
assert_not_contains "$tmp/memory-own.yaml" "241591910" "extraEnv replaces the computed GOMEMLIMIT"
helm template demo "$chart" --set resources.limits=null >"$tmp/memory-none.yaml"
assert_not_contains "$tmp/memory-none.yaml" "GOMEMLIMIT" "no GOMEMLIMIT without a memory limit"

# 3. persistence.existingClaim: no PVC created, Deployment mounts existingClaim.
helm template demo "$chart" \
    --set persistence.enabled=true \
    --set persistence.existingClaim=preexisting-tollarch-data \
    >"$tmp/existing-claim.yaml"
assert_not_contains "$tmp/existing-claim.yaml" "kind: PersistentVolumeClaim" "existingClaim skips PVC creation"
assert_contains "$tmp/existing-claim.yaml" "claimName: preexisting-tollarch-data" "existingClaim mounted in Deployment"

# Signed packages use a separate, read-only claim on either database backend.
assert_not_contains "$tmp/default.yaml" "TOLLARCH_EXTENSION_" "no package settings by default"
assert_not_contains "$tmp/default.yaml" "name: extensions" "no package volume by default"
refs=extensions.existingClaim=tollarch-packages,extensions.existingSecret=tollarch-package-key
helm template demo "$chart" --set "extensions.enabled=true,$refs" >"$tmp/packages.yaml"
helm template demo "$chart" -f "$chart/values-postgres-replicas.yaml" \
    --set "extensions.enabled=true,$refs" >"$tmp/pg-packages.yaml"
for rendered in "$tmp/packages.yaml" "$tmp/pg-packages.yaml"; do
    assert_contains "$rendered" '{ name: TOLLARCH_EXTENSION_DIR, value: /etc/tollarch/extensions }' "package directory"
    assert_contains "$rendered" '- name: TOLLARCH_EXTENSION_PUBLIC_KEY' "signing public key"
    assert_contains "$rendered" 'secretKeyRef: { name: "tollarch-package-key", key: TOLLARCH_EXTENSION_PUBLIC_KEY }' "required Secret key"
    assert_contains "$rendered" '{ name: extensions, mountPath: /etc/tollarch/extensions, readOnly: true }' "read-only mount"
    assert_contains "$rendered" 'persistentVolumeClaim: { claimName: "tollarch-packages", readOnly: true }' "read-only source"
    assert_contains "$rendered" "runAsUser: 65532" "package reader user"
    assert_contains "$rendered" "fsGroup: 65532" "package reader group"
done
assert_contains "$tmp/packages.yaml" "claimName: demo-tollarch" "separate SQLite data"
assert_not_contains "$tmp/pg-packages.yaml" "kind: PersistentVolumeClaim" "no PVC created for packages"
assert_contains "$tmp/pg-packages.yaml" "mountPath: /keys" "PostgreSQL keys retained"

# Sites that already provide these variables can keep doing so with the option off.
helm template demo "$chart" --set "$refs" \
    --set extraEnv.TOLLARCH_EXTENSION_DIR=/existing,extraEnv.TOLLARCH_EXTENSION_PUBLIC_KEY=external >"$tmp/own.yaml"
assert_contains "$tmp/own.yaml" '{ name: TOLLARCH_EXTENSION_DIR, value: "/existing" }' "custom package directory"
assert_contains "$tmp/own.yaml" '{ name: TOLLARCH_EXTENSION_PUBLIC_KEY, value: "external" }' "custom public key"
assert_not_contains "$tmp/own.yaml" "name: extensions" "custom settings add no claim"

reject_packages() {
    expected=$1
    shift
    if helm template demo "$chart" --set extensions.enabled=true "$@" >"$tmp/bad.yaml" 2>"$tmp/bad.err"; then
        echo "FAIL: missing validation for $expected" >&2
        exit 1
    fi
    assert_contains "$tmp/bad.err" "$expected" "package configuration error"
}
reject_packages extensions.existingClaim --set extensions.existingSecret=tollarch-package-key
reject_packages extensions.existingSecret --set extensions.existingClaim=tollarch-packages
reject_packages extensions.existingClaim --set "$refs" --set-string 'extensions.existingClaim= '
reject_packages extensions.existingSecret --set "$refs" --set extensions.existingSecret=bad/name
reject_packages extensions.existingSecret --set "$refs" --set extensions.existingSecret=demo-tollarch
reject_packages extensions.enabled --set "$refs" --set-string extensions.enabled=false
reject_packages extensions --set "$refs" --set extensions.mountPath=/custom
reject_packages extensions --set "$refs" --set extensions.readOnly=false
reject_packages extensions.existingClaim --set "$refs" --set extensions.existingClaim=demo-tollarch
reject_packages extensions.existingClaim --set "$refs" --set persistence.existingClaim=tollarch-packages
for variable in TOLLARCH_EXTENSION_DIR TOLLARCH_EXTENSION_PUBLIC_KEY; do
    reject_packages "$variable" --set "$refs" --set "extraEnv.$variable=duplicate"
    reject_packages "$variable" --set "$refs" --set "secretEnv.$variable=duplicate"
done

# 4. Ingress streaming defaults, override, and opt-out.
helm template demo "$chart" \
    --set ingress.enabled=true \
    --set ingress.className=nginx \
    --set ingress.host=ai.example.com \
    >"$tmp/ingress-default.yaml"
assert_contains "$tmp/ingress-default.yaml" "kind: Ingress" "Ingress rendered"
assert_contains "$tmp/ingress-default.yaml" 'nginx.ingress.kubernetes.io/proxy-read-timeout: "600"' "default proxy-read-timeout"
assert_contains "$tmp/ingress-default.yaml" 'nginx.ingress.kubernetes.io/proxy-buffering: "off"' "default proxy-buffering"

helm template demo "$chart" \
    --set ingress.enabled=true \
    --set 'ingress.annotations.nginx\.ingress\.kubernetes\.io/proxy-read-timeout=900' \
    --set 'ingress.annotations.custom\.example\.com/flag=enabled' \
    >"$tmp/ingress-override.yaml"
assert_contains "$tmp/ingress-override.yaml" 'nginx.ingress.kubernetes.io/proxy-read-timeout: "900"' "override proxy-read-timeout"
assert_contains "$tmp/ingress-override.yaml" 'nginx.ingress.kubernetes.io/proxy-buffering: "off"' "preserved proxy-buffering"
assert_contains "$tmp/ingress-override.yaml" 'custom.example.com/flag: enabled' "custom ingress annotation"

helm template demo "$chart" \
    --set ingress.enabled=true \
    --set ingress.streamingDefaults=false \
    >"$tmp/ingress-no-defaults.yaml"
assert_not_contains "$tmp/ingress-no-defaults.yaml" "proxy-read-timeout" "streamingDefaults=false omits proxy-read-timeout"
assert_not_contains "$tmp/ingress-no-defaults.yaml" "proxy-buffering" "streamingDefaults=false omits proxy-buffering"

# 5. PodDisruptionBudget: default minAvailable, maxUnavailable, and mutual exclusion.
helm template demo "$chart" --set podDisruptionBudget.enabled=true >"$tmp/pdb-default.yaml"
assert_contains "$tmp/pdb-default.yaml" "kind: PodDisruptionBudget" "PDB rendered"
assert_contains "$tmp/pdb-default.yaml" "minAvailable: 1" "PDB default minAvailable"

helm template demo "$chart" \
    --set podDisruptionBudget.enabled=true \
    --set-string podDisruptionBudget.minAvailable="" \
    >"$tmp/pdb-empty-str.yaml"
assert_contains "$tmp/pdb-empty-str.yaml" "minAvailable: 1" "PDB empty string falls back to default minAvailable"

helm template demo "$chart" \
    --set podDisruptionBudget.enabled=true \
    --set podDisruptionBudget.maxUnavailable=0 \
    >"$tmp/pdb-max.yaml"
assert_contains "$tmp/pdb-max.yaml" "maxUnavailable: 0" "PDB maxUnavailable rendered"
assert_not_contains "$tmp/pdb-max.yaml" "minAvailable:" "PDB omits minAvailable when maxUnavailable is set"

if helm template demo "$chart" \
    --set podDisruptionBudget.enabled=true \
    --set podDisruptionBudget.minAvailable=1 \
    --set podDisruptionBudget.maxUnavailable=1 \
    >"$tmp/pdb-both.out" 2>"$tmp/pdb-both.err"; then
    echo "FAIL: PDB unexpectedly accepted both minAvailable and maxUnavailable" >&2
    exit 1
fi

# 6. Gateway API HTTPRoute.
helm template demo "$chart" \
    --set httpRoute.enabled=true \
    --set 'httpRoute.annotations.example\.com/tier=prod' \
    --set 'httpRoute.parentRefs[0].name=shared-gateway' \
    --set 'httpRoute.parentRefs[0].namespace=gateway-system' \
    --set 'httpRoute.hostnames[0]=ai.example.com' \
    >"$tmp/httproute.yaml"
assert_contains "$tmp/httproute.yaml" "apiVersion: gateway.networking.k8s.io/v1" "HTTPRoute apiVersion"
assert_contains "$tmp/httproute.yaml" "kind: HTTPRoute" "HTTPRoute kind"
assert_contains "$tmp/httproute.yaml" "name: shared-gateway" "HTTPRoute parentRefs"
assert_contains "$tmp/httproute.yaml" "ai.example.com" "HTTPRoute hostnames"
assert_contains "$tmp/httproute.yaml" "type: PathPrefix" "HTTPRoute default match"
assert_contains "$tmp/httproute.yaml" "name: demo-tollarch" "HTTPRoute backendRef service"
assert_contains "$tmp/httproute.yaml" "example.com/tier: prod" "HTTPRoute annotations"

helm template demo "$chart" \
    --set httpRoute.enabled=true \
    --set-json 'httpRoute.rules=[]' \
    >"$tmp/httproute-empty-rules.yaml"
assert_not_contains "$tmp/httproute-empty-rules.yaml" "rules:" "HTTPRoute omits empty rules"

# 7. HPA rejected cleanly under SQLite single-writer mode.
for extra in "" "--set database.type=postgres" "--set persistence.enabled=false"; do
    # shellcheck disable=SC2086
    if helm template demo "$chart" --set autoscaling.enabled=true $extra >"$tmp/hpa.out" 2>"$tmp/hpa.err"; then
        echo "FAIL: HPA unexpectedly allowed with: $extra" >&2
        exit 1
    fi
    if [ -s "$tmp/hpa.out" ] || ! grep -Fq "SQLite" "$tmp/hpa.err"; then
        echo "FAIL: expected SQLite rejection and no resources for HPA ($extra)" >&2
        exit 1
    fi
done

# 7b. Several replicas on PostgreSQL: multi-replica, RollingUpdate, no SQLite PVC, HPA, and optional OIDC.
helm template demo "$chart" \
    --set database.type=postgresql \
    --set database.existingSecret=tollarch-pg-secret \
    --set replicaCount=3 \
    --set oidc.enabled=false \
    >"$tmp/pg-replicas.yaml"
assert_contains "$tmp/pg-replicas.yaml" "replicas: 3" "several replicas on PostgreSQL allow replicaCount > 1"
assert_contains "$tmp/pg-replicas.yaml" "type: RollingUpdate" "several replicas on PostgreSQL use RollingUpdate"
assert_contains "$tmp/pg-replicas.yaml" "name: TOLLARCH_DATABASE_URL" "several replicas on PostgreSQL inject TOLLARCH_DATABASE_URL"
assert_contains "$tmp/pg-replicas.yaml" "name: tollarch-pg-secret" "several replicas on PostgreSQL wire database.existingSecret"
assert_contains "$tmp/pg-replicas.yaml" "issuer: !env-optional TOLLARCH_OIDC_ISSUER" "optional OIDC renders !env-optional"
assert_not_contains "$tmp/pg-replicas.yaml" "kind: PersistentVolumeClaim" "several replicas on PostgreSQL omit SQLite PVC"
assert_not_contains "$tmp/pg-replicas.yaml" "claimName:" "several replicas on PostgreSQL do not mount PVC claim"
assert_not_contains "$tmp/pg-replicas.yaml" "mountPath: /var/lib/tollarch" "several replicas on PostgreSQL do not mount SQLite volume"

helm template demo "$chart" \
    --set database.type=postgresql \
    --set database.url="postgresql://tollarch@db.internal:5432/tollarch?sslmode=require" \
    --set autoscaling.enabled=true \
    >"$tmp/pg-hpa.yaml"
assert_contains "$tmp/pg-hpa.yaml" "kind: HorizontalPodAutoscaler" "several replicas on PostgreSQL enable HPA"
assert_contains "$tmp/pg-hpa.yaml" "minReplicas: 2" "PostgreSQL HPA minReplicas"

# 8. NOTES.txt tailored to port-forward, Ingress, HTTPRoute, and existingClaim.
render_notes "$tmp/notes-default.txt"
assert_contains "$tmp/notes-default.txt" "port-forward svc/demo-tollarch 8080:80" "default NOTES port-forward"
assert_contains "$tmp/notes-default.txt" "http://localhost:8080/readyz" "default NOTES /readyz"
assert_contains "$tmp/notes-default.txt" "http://localhost:8080/setup" "default NOTES /setup"

render_notes "$tmp/notes-ingress.txt" \
    --set ingress.enabled=true \
    --set ingress.host=ai.example.com \
    --set 'ingress.tls[0].secretName=ai-tls'
assert_contains "$tmp/notes-ingress.txt" "https://ai.example.com" "ingress NOTES URL"
assert_contains "$tmp/notes-ingress.txt" "https://ai.example.com/readyz" "ingress NOTES /readyz"
assert_contains "$tmp/notes-ingress.txt" "https://ai.example.com/setup" "ingress NOTES /setup"

render_notes "$tmp/notes-httproute.txt" \
    --set httpRoute.enabled=true \
    --set 'httpRoute.hostnames[0]=gw.example.com' \
    --set persistence.existingClaim=preexisting-tollarch-data
assert_contains "$tmp/notes-httproute.txt" "https://gw.example.com" "HTTPRoute NOTES URL"
assert_contains "$tmp/notes-httproute.txt" "https://gw.example.com/readyz" "HTTPRoute NOTES /readyz"
assert_contains "$tmp/notes-httproute.txt" "https://gw.example.com/setup" "HTTPRoute NOTES /setup"
assert_contains "$tmp/notes-httproute.txt" 'existing PVC "preexisting-tollarch-data"' "NOTES existingClaim mention"

render_notes "$tmp/notes-pg.txt" --set database.type=postgresql
assert_contains "$tmp/notes-pg.txt" "PostgreSQL mode enabled" "NOTES PostgreSQL mention"

# Image tag: a chart packaged like release.yml must pull its own release image.
helm package "$chart" --version 9.9.9 --app-version v9.9.9 --destination "$tmp/pkg" >/dev/null
helm template demo "$tmp/pkg/tollarch-9.9.9.tgz" --set mockMcp.enabled=true >"$tmp/release-image.yaml"
assert_contains "$tmp/release-image.yaml" 'image: "ghcr.io/caoergou/tollarch:v9.9.9"' "release chart defaults image tag to appVersion"
assert_not_contains "$tmp/release-image.yaml" "tollarch:dev" "release chart does not pull the dev tag"
if [ "$(grep -c 'tollarch:v9.9.9' "$tmp/release-image.yaml")" -ne 2 ]; then
    echo "FAIL: gateway and mock-mcp both use the release tag" >&2
    exit 1
fi
helm template demo "$tmp/pkg/tollarch-9.9.9.tgz" --set image.tag=v1.2.3 >"$tmp/pinned-image.yaml"
assert_contains "$tmp/pinned-image.yaml" 'image: "ghcr.io/caoergou/tollarch:v1.2.3"' "explicit image.tag overrides appVersion"
digest=$(printf '%064d' 0)
helm template demo "$tmp/pkg/tollarch-9.9.9.tgz" \
    --set image.repository=registry.example.com/tollarch@sha256 \
    --set-string image.tag="$digest" >"$tmp/digest-image.yaml"
assert_contains "$tmp/digest-image.yaml" "image: \"registry.example.com/tollarch@sha256:$digest\"" "digest pin renders repository@sha256:digest"
assert_contains "$tmp/default.yaml" 'image: "ghcr.io/caoergou/tollarch:dev"' "in-repo chart defaults to the dev tag"

assert_contains "$tmp/default.yaml" 'command: ["tollarch-server"]' "Deployment runs tollarch-server entrypoint"
if [ "$(grep -Fc 'command: ["tollarch-server"]' "$tmp/release-image.yaml")" -ne 2 ]; then
    echo "FAIL: gateway and mock-mcp must both run tollarch-server" >&2
    exit 1
fi
assert_contains "$tmp/notes-default.txt" "tollarch-server setup-token" "NOTES references tollarch-server setup-token"

echo "HELM1b production chart checks passed"
