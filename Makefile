VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
IMAGE   ?= ghcr.io/caoergou/portico:dev

.PHONY: build connect-bin test check check-fast check-web check-go check-tests fmt-check vulncheck run validate docker up down helm-lint helm-test site check-site web web-check

build:
	go build -ldflags "-X github.com/caoergou/portico/internal/gateway.Version=$(VERSION)" -o bin/portico-server ./cmd/portico-server
	go build -ldflags "-X main.Version=$(VERSION)" -o bin/portico ./cmd/portico

connect-bin:
	@rm -rf bin/connect-bin && mkdir -p bin/connect-bin
	@for target in "darwin arm64" "darwin amd64" "linux amd64" "linux arm64" "windows amd64" "windows arm64"; do \
		set -- $$target; \
		ext=""; [ "$$1" = "windows" ] && ext=".exe"; \
		echo "Building portico-$$1-$$2$$ext..."; \
		CGO_ENABLED=0 GOOS="$$1" GOARCH="$$2" go build -trimpath -ldflags "-s -w -X main.Version=$(VERSION)" -o "bin/connect-bin/portico-$$1-$$2$$ext" ./cmd/portico || exit 1; \
	done
	@(cd bin/connect-bin && sha256sum portico-* > SHA256SUMS)

test: check

# The web console needs Node.js 22.12 or later; the build lands in
# internal/gateway/webui/dist, which go:embed packs into the binary.
web:
	@if ! command -v node >/dev/null 2>&1 || ! command -v npm >/dev/null 2>&1; then \
		echo "make web needs Node.js 22.12 or later with npm on PATH (https://nodejs.org)."; \
		exit 1; \
	fi
	npm --prefix web ci --no-audit --no-fund
	npm --prefix web run build

web-check: web
	npm --prefix web run lint
	npm --prefix web run typecheck
	npm --prefix web test

# The full gate. check-fast runs the same list without the race detector.
RACE ?= -race
check-fast:
	@$(MAKE) --no-print-directory check RACE=

check:
	@$(MAKE) --no-print-directory fmt-check
	@$(MAKE) --no-print-directory check-web
	@$(MAKE) --no-print-directory check-tests
	@$(MAKE) --no-print-directory check-go

fmt-check:
	@unformatted="$$(gofmt -l .)"; \
	if [ -n "$$unformatted" ]; then \
		echo "gofmt: these files are not formatted:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

# The three parts of the full gate. CI runs them side by side on three machines,
# where check-go and check-tests need the output of "make web" first.
check-web: web-check
	node --test scripts/test_portal_onboarding.cjs
	node --test scripts/test_admin_onboarding.cjs
	node --test scripts/test_portal_contract.cjs
	node --test scripts/test_pr_visual_evidence.cjs

check-tests:
	RACE=$(RACE) sh scripts/test_go.sh

check-go: fmt-check
	go vet ./...
	PORTICO_MOCK_MCP_URL=http://127.0.0.1:9100/mcp go run ./cmd/portico-server validate -config examples/demo/portico.yaml
	go build -trimpath -buildvcs=false -o bin/portico-server ./cmd/portico-server
	go build -trimpath -buildvcs=false -o bin/portico ./cmd/portico
	@if helm version --short >/dev/null 2>&1; then \
		$(MAKE) --no-print-directory helm-test; \
	else \
		echo "helm not installed or cannot run here; chart tests skipped (run 'make helm-test')."; \
	fi
	@if command -v govulncheck >/dev/null 2>&1; then \
		govulncheck ./...; \
	else \
		echo "govulncheck not installed; skipped (run 'make vulncheck')."; \
	fi

# Dependency vulnerability scans: Go modules (reachable code) and production npm packages.
# Not ?=: a CI image can set a variable of this name to its own version.
GOVULNCHECK_VERSION := v1.11.0
vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...
	cd web && npm audit --omit=dev --audit-level=high

# Run locally with the demo config; starts the mock MCP server too.
run: build
	@bin/portico-server mock-mcp -listen :9100 & \
	PORTICO_MOCK_MCP_URL=http://127.0.0.1:9100/mcp bin/portico-server serve -config examples/demo/portico.yaml; \
	kill %1 2>/dev/null || true

validate: build
	bin/portico-server validate -config examples/demo/portico.yaml

docker:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE) .

up:
	docker compose up --build -d

down:
	docker compose down

helm-lint:
	helm lint deploy/helm/portico && helm template demo deploy/helm/portico >/dev/null

# Render assertions for the Helm chart; release.yml runs the same scripts before publishing.
helm-test:
	sh deploy/helm/portico/tests/production.sh
	sh deploy/helm/portico/tests/replicas.sh

site:
	python3 scripts/gen_site.py .

# Builds the site again and fails when docs/ then differs from the commit: a
# page edited by hand, or a source changed without `make site`. CI runs it with
# the Python-Markdown version in scripts/requirements-site.txt. It is not a part
# of `make check`, which needs no Python-Markdown.
check-site:
	@if [ -n "$$(git status --porcelain -- docs)" ]; then \
		echo "check-site: docs/ has changes that are not committed. Commit them first: the check compares the build with the commit."; \
		git status --porcelain -- docs; \
		exit 1; \
	fi
	@$(MAKE) --no-print-directory site
	@changed="$$(git status --porcelain -- docs)"; \
	if [ -n "$$changed" ]; then \
		echo "check-site: FAIL. After the build, docs/ differs from the commit:"; \
		echo "$$changed"; \
		git --no-pager diff --stat -- docs; \
		echo "A generated page was edited by hand, or a source changed without the build. Run 'make site' with the Python-Markdown version in scripts/requirements-site.txt and commit the result."; \
		exit 1; \
	fi
	@echo "check-site: OK. The committed pages are what scripts/gen_site.py builds."
