#!/usr/bin/env bash
# Run the replica acceptance suite against a disposable PostgreSQL 16 server.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
cid=$(docker run -d --rm -e POSTGRES_HOST_AUTH_METHOD=trust -p 127.0.0.1::5432 postgres:16-alpine)
cleanup() {
    if ! docker rm -f -v "$cid" >/dev/null 2>&1; then
        [[ -z $(docker ps -aq --filter "id=$cid") ]]
    fi
    echo "Removed PostgreSQL container $cid"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
for ((attempt=0; attempt<60; attempt++)); do
    if docker exec "$cid" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then break; fi
    sleep 0.25
done
docker exec "$cid" psql -U postgres -Atc 'SHOW server_version'
address=$(docker port "$cid" 5432/tcp)
export TOLLARCH_TEST_POSTGRES_URL="postgres://postgres@${address}/postgres?sslmode=disable"
"$root/scripts/shared_machine.sh" run -C "$root" \
    go test -count=1 -timeout=2m -v ./internal/gateway \
    -run '^TestPostgres(Replica((Crash)?Acceptance|Guardrail.*|CountTokensOffKindsTightening)|AdminProbesConfirmStoredPolicy)$'
