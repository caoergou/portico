#!/bin/sh
# Exercise the gateway Deployment offline, including Helm's string and JSON inputs.
set -eu
chart=$(CDPATH= cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

accept() {
    expected=$1
    shift
    helm lint "$chart" "$@" >"$tmp/lint" || { cat "$tmp/lint" >&2; exit 1; }
    helm template audit "$chart" --show-only templates/deployment.yaml "$@" >"$tmp/out"
    if ! grep -qx "  replicas: $expected" "$tmp/out"; then
        echo "Expected $expected gateway replicas for $*" >&2
        exit 1
    fi
}

reject() {
    if helm template audit "$chart" "$@" >"$tmp/out" 2>"$tmp/err"; then
        echo "Unexpectedly accepted $*" >&2
        exit 1
    fi
    if [ -s "$tmp/out" ] || ! grep -q 'SQLite' "$tmp/err" || ! grep -q 'replicaCount' "$tmp/err"; then
        echo "Expected a SQLite replicaCount error and no resources for $*" >&2
        exit 1
    fi
}

accept 1
accept 1 -f "$chart/values-demo.yaml"
for count in 0 1; do
    accept "$count" --set "replicaCount=$count"
    accept "$count" --set-string "replicaCount=$count"
done

reject --set replicaCount=2
reject --is-upgrade --set replicaCount=2
reject --set persistence.enabled=false,replicaCount=2
reject --set database.type=postgres,replicaCount=2
reject --set postgresql.enabled=true,replicaCount=2
reject --set database.external.existingSecret=tollarch-db,replicaCount=2
reject -f "$chart/values-demo.yaml" --set replicaCount=2

for value in 2 02 01 1.0 1e0 ' 1' '1 ' ''; do
    reject --set-string "replicaCount=$value"
done
for value in -1 1.5 true false null '[1]' '{"count":1}'; do
    reject --set-json "replicaCount=$value"
done
reject --set 'replicaCount[0]=1'
reject --set replicaCount.count=1

# PostgreSQL mode allows multiple replicas without any SQLite PVC.
accept 3 --set database.type=postgresql,replicaCount=3,database.existingSecret=tollarch-pg
helm template audit "$chart" --set database.type=postgresql,replicaCount=3,database.existingSecret=tollarch-pg >"$tmp/pg.yaml"
if grep -Fq "kind: PersistentVolumeClaim" "$tmp/pg.yaml" || grep -Fq "claimName:" "$tmp/pg.yaml"; then
    echo "Unexpected SQLite PVC in PostgreSQL mode" >&2
    exit 1
fi

# Documented multi-replica PostgreSQL values file: 3 replicas, RollingUpdate, probes, PDB, no SQLite PVC.
pg_values="$chart/values-postgres-replicas.yaml"
accept 3 -f "$pg_values"
helm template audit "$chart" -f "$pg_values" >"$tmp/pg-values.yaml"
for required in \
    "replicas: 3" \
    "type: RollingUpdate" \
    "name: TOLLARCH_DATABASE_URL" \
    "name: tollarch-postgres" \
    "key: TOLLARCH_DATABASE_URL" \
    "path: /readyz" \
    "path: /healthz" \
    "kind: PodDisruptionBudget" \
    "maxUnavailable: 1" \
    'value: "/keys/operator.sock"'
do
    if ! grep -Fq -- "$required" "$tmp/pg-values.yaml"; then
        echo "Missing expected line in values-postgres-replicas.yaml render: $required" >&2
        exit 1
    fi
done
for forbidden in "kind: PersistentVolumeClaim" "claimName:" "mountPath: /var/lib/tollarch" "type: Recreate"; do
    if grep -Fq -- "$forbidden" "$tmp/pg-values.yaml"; then
        echo "Unexpected line in values-postgres-replicas.yaml render: $forbidden" >&2
        exit 1
    fi
done

# Reject combining the multi-replica values file with SQLite.
reject -f "$pg_values" --set database.type=sqlite
reject -f "$pg_values" --set database.type=postgres

# Enabling persistence flags alongside PostgreSQL must still render no SQLite PVC or mount.
helm template audit "$chart" -f "$pg_values" --set persistence.enabled=true,persistence.existingClaim=old-sqlite >"$tmp/pg-pvc-ignored.yaml"
for forbidden in "kind: PersistentVolumeClaim" "claimName:" "mountPath: /var/lib/tollarch"; do
    if grep -Fq -- "$forbidden" "$tmp/pg-pvc-ignored.yaml"; then
        echo "Unexpected SQLite volume when persistence is enabled with values-postgres-replicas.yaml: $forbidden" >&2
        exit 1
    fi
done

echo "SQLite and PostgreSQL replica checks passed"
