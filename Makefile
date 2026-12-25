SHELL := bash
.SHELLFLAGS := -euo pipefail -c
.DEFAULT_GOAL := check
MAKEFLAGS += --no-print-directory

PROGRAMS := acasad acasa-hostd acasa-filed acasa-updater acasa
WEB := bun run --cwd web
WEB_READY := web/node_modules/.installed

# ---- Build ----

.PHONY: build web programs
build: web
	$(MAKE) programs

web: $(WEB_READY)
	$(WEB) build

# TEST_SITE is only for tests, too: such a build trusts the test key, which
# everybody can calculate, and looks for new versions at this address.
BIN := bin
MODULE := github.com/acasaorg/acasa/internal
programs:
	mkdir -p $(BIN)
	CGO_ENABLED=0 go build -trimpath -ldflags "$(if $(VERSION),-X $(MODULE)/brand.version=$(VERSION)) $(if $(TEST_SITE),-X \
		$(MODULE)/channel.site=$(TEST_SITE) -X $(MODULE)/channel.offlineKey=$$(go run ./internal/channel/testsite))" -o $(BIN)/ $(addprefix ./cmd/,$(PROGRAMS))

# An archive for the installer, for this processor or with GOARCH=arm64. VERSION
# is only for tests of the update.
.PHONY: release
release: build
	mkdir -p dist
	echo "$(or $(VERSION),$$(go version -m bin/acasa | awk '$$1 == "mod" {print $$3}'))" > dist/version
	tar --owner=0 --group=0 --transform='s,^,acasa/,' -czf dist/acasa$(addprefix -,$(VERSION))-linux-$$(go env GOARCH).tar.gz \
		$(addprefix bin/,$(PROGRAMS)) -C install units -C ../dist version

$(WEB_READY): web/bun.lock web/package.json web/client-generator/package.json
	bun install --cwd web --frozen-lockfile
	touch $@

# ---- Development ----

.PHONY: dev dev-api dev-host dev-web
dev: $(WEB_READY)
	mkdir -p .dev
	$(MAKE) -j3 dev-api dev-host dev-web

dev-api:
	watchexec --restart --exts go,json --ignore 'web/src/**' -- go run ./cmd/acasad --database .dev/acasa.db --host-socket .dev/hostd.sock

dev-host:
	watchexec --restart --exts go -- go run ./cmd/acasa-hostd --fake --socket .dev/hostd.sock --dir .dev/hostd

dev-web:
	$(WEB) dev

# ---- Generated files ----

.PHONY: generate
generate: $(WEB_READY)
	sqlc generate
	buf generate
	go run ./internal/api/openapi > api/openapi.json
	$(WEB) generate
	cd web && bun tokens.ts src/tokens.css

# Loads the texts from a local copy of the translations.
TEXTS := ../acasa-translations
.PHONY: texts
texts:
	bun web/texts.ts $(TEXTS)

# ---- Virtual machines ----

# One scenario on one system: make vm-test T=TestMachine VM=debian-13
# All systems run at the same time. Each needs 1 GB of memory.
VM := debian-13 ubuntu-24.04 ubuntu-26.04
T := .
.PHONY: vm-test
vm-test:
	$(MAKE) release VERSION=v99.1.0 TEST_SITE=http://127.0.0.1:9000
	$(MAKE) release VERSION=v99.0.0 TEST_SITE=http://127.0.0.1:9000
	CGO_ENABLED=0 go build -o dist/ ./internal/channel/testsite
	$(MAKE) release
	go test ./test/vm -list '$(T)' | grep ^Test || { echo "no scenario is called $(T)"; exit 1; }
	$(MAKE) -k -j3 --output-sync=target $(addprefix vm-on-,$(VM))
vm-on-%:
	ACASA_VM="$*" go test ./test/vm -count=1 -timeout 50m -v -run '$(T)'

# ---- Checks ----

CHECKS := check-go-format check-go-lint check-go-test check-go-modules check-proto \
	check-web-format check-web-lint check-web-types check-web-test check-web-build \
	check-generated check-queries check-links check-merged check-secrets check-agent-block

.PHONY: check race $(CHECKS)
check: $(WEB_READY)
	$(MAKE) -j4 --output-sync=target $(CHECKS)

check-agent-block:
	python3 .agents/block-disk-commands.py --test
check-go-format:
	golangci-lint fmt --diff
check-go-lint:
	golangci-lint run
check-go-test:
	go test ./...
check-go-modules:
	go mod tidy -diff
check-proto:
	buf format --diff --exit-code
	buf lint
check-web-format:
	$(WEB) fmt:check
check-web-lint:
	$(WEB) lint
check-web-types:
	$(WEB) typecheck
check-web-test:
	$(WEB) test
check-web-build:
	$(WEB) build --outDir ../.dev/web-build --logLevel warn

# Generates a second copy in .dev and compares it with what is committed.
check-generated:
	mkdir -p .dev/generated
	go run ./internal/api/openapi > .dev/generated/openapi.json
	CLIENT_OUT=../../.dev/generated/client $(WEB) generate > /dev/null
	cd web && bun tokens.ts ../.dev/generated/tokens.css
	bun web/texts.ts --check
	buf generate --output .dev/generated/proto
	diff -u api/openapi.json .dev/generated/openapi.json && diff -ru web/src/api .dev/generated/client \
		&& diff -u web/src/tokens.css .dev/generated/tokens.css \
		&& diff -ru internal/hostd/hostdv1 .dev/generated/proto/internal/hostd/hostdv1 \
		|| { echo 'Generated files are out of date. Run "make generate" and commit the result.'; exit 1; }

# Compares the committed queries with what sqlc would write.
check-queries:
	sqlc diff

check-links:
	lychee --offline --include-fragments --no-progress --exclude-path node_modules '**/*.md'
# What git leaves in a file when two changes don't fit together.
check-merged:
	! git grep -nE '^(<{7}|>{7}|[|]{7}) '
check-secrets:
	betterleaks git --redact .

# Everything that a pull request has to pass, on your own computer. Some minutes.
.PHONY: verify
verify:
	$(MAKE) check
	$(MAKE) race
	$(MAKE) e2e
	GOARCH=arm64 CGO_ENABLED=0 go build -o /dev/null ./cmd/...
	git diff --quiet "$$(git merge-base origin/main HEAD)" -- $(SYSTEM) || $(MAKE) vm-test

# A change to one of these is tried in the virtual machines. Add new packages that run on the server as root or at the start.
SYSTEM := cmd db install test/vm go.mod go.sum mise.toml Makefile $(addprefix internal/,accounts api brand channel database doctor hostd \
	installer network password platform release selfupdate service storage updates)

# Slower. Uses Chrome, or Firefox where there is no Chrome.
.PHONY: e2e
e2e: build
	$(MAKE) programs BIN=.dev/e2e-bin PROGRAMS="acasad acasa-hostd" VERSION=v98.0.0 TEST_SITE=http://127.0.0.1:9
	go build -o .dev/e2e-bin/ ./internal/channel/testsite
	E2E_FIREFOX="$$([ -e /opt/google/chrome/chrome ] || command -v firefox)" $(WEB) e2e --trace off

# Slower. Needs a C compiler.
.PHONY: race
race:
	CGO_ENABLED=1 go test -race ./...
