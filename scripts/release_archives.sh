dist_dir="$RUNNER_TEMP/dist"
mkdir -p "$dist_dir"
sed "s|__TAG__|$TAG|g" deploy/binary/README.md > "$RUNNER_TEMP/README.md"
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
  goos="${target%/*}"
  goarch="${target#*/}"
  stage="$RUNNER_TEMP/stage_${goos}_${goarch}"
  mkdir -p "$stage"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath \
    -ldflags "-s -w -X github.com/caoergou/tollarch/internal/gateway.Version=$TAG" \
    -o "$stage/tollarch-server" ./cmd/tollarch-server
  cp LICENSE "$RUNNER_TEMP/README.md" "$stage/"
  archive="tollarch-server_${TAG}_${goos}_${goarch}.tar.gz"
  tar -czf "$dist_dir/$archive" -C "$stage" tollarch-server LICENSE README.md

  c_stage="$RUNNER_TEMP/stage_connect_${goos}_${goarch}"
  mkdir -p "$c_stage"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath \
    -ldflags "-s -w -X main.Version=$TAG" \
    -o "$c_stage/tollarch" ./cmd/tollarch
  cp LICENSE "$RUNNER_TEMP/README.md" "$c_stage/"
  c_archive="tollarch_${TAG}_${goos}_${goarch}.tar.gz"
  tar -czf "$dist_dir/$c_archive" -C "$c_stage" tollarch LICENSE README.md
done
for goarch in amd64 arm64; do
  w_stage="$RUNNER_TEMP/stage_connect_windows_${goarch}"
  mkdir -p "$w_stage"
  CGO_ENABLED=0 GOOS=windows GOARCH="$goarch" go build -trimpath \
    -ldflags "-s -w -X main.Version=$TAG" \
    -o "$w_stage/tollarch.exe" ./cmd/tollarch
  cp LICENSE "$RUNNER_TEMP/README.md" "$w_stage/"
  w_archive="tollarch_${TAG}_windows_${goarch}.zip"
  if command -v zip >/dev/null 2>&1; then
    (cd "$w_stage" && zip -q "$dist_dir/$w_archive" tollarch.exe LICENSE README.md)
  else
    (cd "$w_stage" && python3 -m zipfile -c "$dist_dir/$w_archive" tollarch.exe LICENSE README.md)
  fi
done
