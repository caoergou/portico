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
    go build -trimpath -ldflags "-s -w -X github.com/caoergou/portico/internal/gateway.Version=${VERSION}" -o /out/portico-server ./cmd/portico-server \
 && mkdir -p /out/data /out/keys /out/connect-bin \
 && for target in "darwin arm64" "darwin amd64" "linux amd64" "linux arm64" "windows amd64" "windows arm64"; do \
      set -- $target; \
      ext=""; [ "$1" = "windows" ] && ext=".exe"; \
      GOOS="$1" GOARCH="$2" CGO_ENABLED=0 \
        go build -trimpath -ldflags "-s -w -X main.Version=${VERSION}" -o "/out/connect-bin/portico-$1-$2$ext" ./cmd/portico || exit 1; \
    done \
 && (cd /out/connect-bin && sha256sum portico-* > SHA256SUMS) \
 && printf '%s\n' "${VERSION}" > /out/connect-bin/VERSION

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/portico-server /usr/local/bin/portico-server
COPY --from=build /out/connect-bin /etc/portico/connect-bin
COPY plugins /etc/portico/plugins
COPY examples/demo/plugins /etc/portico/demo-plugins
COPY examples/demo/skills /etc/portico/skills
COPY deploy/selfhost/portico.yaml /etc/portico/selfhost/portico.yaml
COPY deploy/selfhost/plugins /etc/portico/selfhost/plugins
COPY --from=build --chown=65532:65532 /out/data /var/lib/portico
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build --chown=65532:65532 /out/keys /keys
ENV PORTICO_PLUGINS=/etc/portico/plugins \
    PORTICO_DEMO_PLUGINS=/etc/portico/demo-plugins \
    PORTICO_DATABASE=/var/lib/portico/portico.db \
    PORTICO_CONNECT_BIN_DIR=/etc/portico/connect-bin
VOLUME /keys
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=4s --retries=3 CMD ["portico-server", "healthcheck", "-url", "http://127.0.0.1:8080/readyz"]
USER 65532:65532
ENTRYPOINT ["portico-server"]
CMD ["serve"]
