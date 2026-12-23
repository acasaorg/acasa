SHELL := bash
.SHELLFLAGS := -euo pipefail -c
.DEFAULT_GOAL := check
MAKEFLAGS += --no-print-directory

PROGRAMS := acasad acasa-hostd acasa-filed acasa-updater acasa
WEB := pnpm --dir web
WEB_READY := web/node_modules/.modules.yaml

# ---- Build ----

.PHONY: build web programs
build: web
	$(MAKE) programs

web: $(WEB_READY)
	$(WEB) run build

programs:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -o bin/ $(addprefix ./cmd/,$(PROGRAMS))

$(WEB_READY): web/pnpm-lock.yaml web/package.json web/client-generator/package.json
	$(WEB) install --frozen-lockfile
	touch $@

# ---- Development ----

.PHONY: dev dev-api dev-host dev-web
dev: $(WEB_READY)
	mkdir -p .dev
	$(MAKE) -j3 dev-api dev-host dev-web

dev-api:
	watchexec --restart --exts go,json --ignore 'web/src/**' -- go run ./cmd/acasad

dev-host:
	watchexec --restart --exts go -- go run ./cmd/acasa-hostd --fake --socket .dev/hostd.sock

dev-web:
	$(WEB) run dev

# ---- Generated files ----

.PHONY: generate
generate: $(WEB_READY)
	go run ./internal/api/openapi > api/openapi.json
	$(WEB) run generate

# ---- Checks ----

CHECKS := check-go-format check-go-lint check-go-test check-go-modules \
	check-web-format check-web-lint check-web-types check-web-test check-web-build \
	check-generated check-links check-workflows check-secrets

.PHONY: check race $(CHECKS)
check: $(WEB_READY)
	$(MAKE) -j4 --output-sync=target $(CHECKS)

check-go-format:
	golangci-lint fmt --diff
check-go-lint:
	golangci-lint run
check-go-test:
	go test ./...
check-go-modules:
	go mod tidy -diff
check-web-format:
	$(WEB) run fmt:check
check-web-lint:
	$(WEB) run lint
check-web-types:
	$(WEB) run typecheck
check-web-test:
	$(WEB) run test
check-web-build:
	$(WEB) exec vite build --outDir ../.dev/web-build --logLevel warn

# Generates a second copy in .dev and compares it with what is committed.
check-generated:
	mkdir -p .dev/generated
	go run ./internal/api/openapi > .dev/generated/openapi.json
	CLIENT_OUT=../../.dev/generated/client $(WEB) run generate > /dev/null
	diff -u api/openapi.json .dev/generated/openapi.json && diff -ru web/src/api .dev/generated/client \
		|| { echo 'Generated files are out of date. Run "make generate" and commit the result.'; exit 1; }

check-links:
	lychee --offline --include-fragments --no-progress --exclude-path node_modules '**/*.md'
check-workflows:
	actionlint
	zizmor --offline --quiet .
check-secrets:
	betterleaks git --redact .

# Slower. Needs a C compiler.
race:
	CGO_ENABLED=1 go test -race ./...
