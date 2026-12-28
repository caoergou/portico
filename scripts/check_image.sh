#!/bin/sh
# Builds the image and validates the packaged self-host profile. CI calls this.
set -eu
image=portico:ci
docker build -t "$image" .

export PORTICO_PUBLIC_URL=https://gateway.example.invalid
export PORTICO_OIDC_ISSUER=https://identity.example.invalid
export PORTICO_OIDC_CLIENT_ID=validation
export PORTICO_OIDC_CLIENT_SECRET=local-validation-only
export PORTICO_SESSION_SECRET=0123456789abcdef0123456789abcdef0123456789abcdef
export PORTICO_UPSTREAM_BASE_URL=https://model.example.invalid/v1
export PORTICO_UPSTREAM_MODEL=validation-model
export PORTICO_SECRET_MODEL_UPSTREAM_API_KEY=local-validation-only
profile=/etc/portico/selfhost/portico.yaml

docker compose -f deploy/selfhost/compose.yaml config -q
docker run --rm --network none "$image" validate
docker run --rm --network none \
  -e PORTICO_PUBLIC_URL -e PORTICO_OIDC_ISSUER -e PORTICO_OIDC_CLIENT_ID \
  -e PORTICO_OIDC_CLIENT_SECRET -e PORTICO_SESSION_SECRET -e PORTICO_UPSTREAM_BASE_URL \
  -e PORTICO_UPSTREAM_MODEL -e PORTICO_SECRET_MODEL_UPSTREAM_API_KEY \
  "$image" validate -config "$profile"
# The packaged OIDC profile requires a client secret even though the built-in defaults do not.
if docker run --rm --network none \
  -e PORTICO_PUBLIC_URL -e PORTICO_OIDC_ISSUER -e PORTICO_OIDC_CLIENT_ID \
  -e PORTICO_SESSION_SECRET "$image" validate -config "$profile"; then
  echo "The packaged OIDC profile accepted a missing client secret." >&2
  exit 1
fi
