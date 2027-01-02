dist_dir="$RUNNER_TEMP/dist"
mkdir -p "$RUNNER_TEMP/selfhost" "$dist_dir"
sed "s|github.com/caoergou/tollarch/blob/main/|github.com/caoergou/tollarch/blob/$TAG/|g" deploy/selfhost/README.md > "$RUNNER_TEMP/selfhost/README.md"
cp deploy/selfhost/compose.extensions.yaml "$RUNNER_TEMP/selfhost/"
# Only the source checkout requires a locally built image.
sed -E -e '/^    pull_policy: never$/d' -e 's|^(    image: \$\{TOLLARCH_IMAGE:-)[^}]+(\})$|\1'"$DIGEST_REF"'\2|' deploy/selfhost/compose.yaml > "$RUNNER_TEMP/selfhost/compose.yaml"
test "$(grep -Fxc "    image: \${TOLLARCH_IMAGE:-$DIGEST_REF}" "$RUNNER_TEMP/selfhost/compose.yaml")" -eq 1
test "$(docker compose --env-file /dev/null -f "$RUNNER_TEMP/selfhost/compose.yaml" config --format json | jq -r '.services.tollarch | select((.pull_policy // "missing") == "missing") | .image')" = "$DIGEST_REF"
sed "s|^# TOLLARCH_IMAGE=.*|# TOLLARCH_IMAGE=$DIGEST_REF|" deploy/selfhost/.env.example > "$RUNNER_TEMP/selfhost/.env.example"
cp "$RUNNER_TEMP/selfhost/compose.yaml" "$dist_dir/compose.yaml"
tar -czf "$dist_dir/tollarch-selfhost.tar.gz" -C "$RUNNER_TEMP/selfhost" .

(
  cd "$dist_dir"
  sha256sum \
    "compose.yaml" \
    "tollarch-selfhost.tar.gz" \
    "tollarch-server_${TAG}_linux_amd64.tar.gz" \
    "tollarch-server_${TAG}_linux_arm64.tar.gz" \
    "tollarch-server_${TAG}_darwin_amd64.tar.gz" \
    "tollarch-server_${TAG}_darwin_arm64.tar.gz" \
    "tollarch_${TAG}_linux_amd64.tar.gz" \
    "tollarch_${TAG}_linux_arm64.tar.gz" \
    "tollarch_${TAG}_darwin_amd64.tar.gz" \
    "tollarch_${TAG}_darwin_arm64.tar.gz" \
    "tollarch_${TAG}_windows_amd64.zip" \
    "tollarch_${TAG}_windows_arm64.zip" > SHA256SUMS.txt
  sha256sum -c SHA256SUMS.txt
)
