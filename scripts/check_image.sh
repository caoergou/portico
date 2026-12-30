#!/bin/sh
# Builds the image and validates the packaged self-host profile. CI calls this.
set -eu
image=tollarch:ci
docker build -t "$image" .

export TOLLARCH_PUBLIC_URL=https://gateway.example.invalid
export TOLLARCH_OIDC_ISSUER=https://identity.example.invalid
export TOLLARCH_OIDC_CLIENT_ID=validation
export TOLLARCH_OIDC_CLIENT_SECRET=local-validation-only
export TOLLARCH_SESSION_SECRET=0123456789abcdef0123456789abcdef0123456789abcdef
export TOLLARCH_UPSTREAM_BASE_URL=https://model.example.invalid/v1
export TOLLARCH_UPSTREAM_MODEL=validation-model
export TOLLARCH_SECRET_MODEL_UPSTREAM_API_KEY=local-validation-only
profile=/etc/tollarch/selfhost/tollarch.yaml

docker compose -f deploy/selfhost/compose.yaml config -q
docker run --rm --network none "$image" validate
docker run --rm --network none \
  -e TOLLARCH_PUBLIC_URL -e TOLLARCH_OIDC_ISSUER -e TOLLARCH_OIDC_CLIENT_ID \
  -e TOLLARCH_OIDC_CLIENT_SECRET -e TOLLARCH_SESSION_SECRET -e TOLLARCH_UPSTREAM_BASE_URL \
  -e TOLLARCH_UPSTREAM_MODEL -e TOLLARCH_SECRET_MODEL_UPSTREAM_API_KEY \
  "$image" validate -config "$profile"
# The packaged OIDC profile requires a client secret even though the built-in defaults do not.
if docker run --rm --network none \
  -e TOLLARCH_PUBLIC_URL -e TOLLARCH_OIDC_ISSUER -e TOLLARCH_OIDC_CLIENT_ID \
  -e TOLLARCH_SESSION_SECRET "$image" validate -config "$profile"; then
  echo "The packaged OIDC profile accepted a missing client secret." >&2
  exit 1
fi
