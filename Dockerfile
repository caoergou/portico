# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json web/.npmrc ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY web ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG GOPROXY=https://proxy.golang.org,direct
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
ENV GOPROXY=${GOPROXY} CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY plugins ./plugins
COPY --from=web /src/internal/gateway/webui/dist ./internal/gateway/webui/dist
# Cache mounts keep the module and build caches between builds, so an edit recompiles only the packages it touches.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} CGO_ENABLED=0 \
    go build -trimpath -ldflags "-s -w -X github.com/caoergou/tollarch/internal/gateway.Version=${VERSION}" -o /out/tollarch-server ./cmd/tollarch-server \
 && mkdir -p /out/data /out/keys /out/connect-bin \
 && for target in "darwin arm64" "darwin amd64" "linux amd64" "linux arm64" "windows amd64" "windows arm64"; do \
      set -- $target; \
      ext=""; [ "$1" = "windows" ] && ext=".exe"; \
      GOOS="$1" GOARCH="$2" CGO_ENABLED=0 \
        go build -trimpath -ldflags "-s -w -X main.Version=${VERSION}" -o "/out/connect-bin/tollarch-$1-$2$ext" ./cmd/tollarch || exit 1; \
    done \
 && (cd /out/connect-bin && sha256sum tollarch-* > SHA256SUMS) \
 && printf '%s\n' "${VERSION}" > /out/connect-bin/VERSION

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/tollarch-server /usr/local/bin/tollarch-server
COPY --from=build /out/connect-bin /etc/tollarch/connect-bin
COPY plugins /etc/tollarch/plugins
COPY examples/demo/plugins /etc/tollarch/demo-plugins
COPY examples/demo/skills /etc/tollarch/skills
COPY deploy/selfhost/tollarch.yaml /etc/tollarch/selfhost/tollarch.yaml
COPY deploy/selfhost/plugins /etc/tollarch/selfhost/plugins
COPY --from=build --chown=65532:65532 /out/data /var/lib/tollarch
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build --chown=65532:65532 /out/keys /keys
ENV TOLLARCH_PLUGINS=/etc/tollarch/plugins \
    TOLLARCH_DEMO_PLUGINS=/etc/tollarch/demo-plugins \
    TOLLARCH_DATABASE=/var/lib/tollarch/tollarch.db \
    TOLLARCH_CONNECT_BIN_DIR=/etc/tollarch/connect-bin
VOLUME /keys
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=4s --retries=3 CMD ["tollarch-server", "healthcheck", "-url", "http://127.0.0.1:8080/readyz"]
USER 65532:65532
ENTRYPOINT ["tollarch-server"]
CMD ["serve"]
