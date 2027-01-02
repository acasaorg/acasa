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

# Only for tests of the update, and only from the command line: a variable of the
# environment must never get into a real release.
# TEST_SITE is only for tests, too: such a build looks for new versions at this
# address instead of our GitHub.
ifneq ($(origin TEST_VERSION),command line)
TEST_VERSION :=
endif
ifneq ($(origin TEST_SITE),command line)
TEST_SITE :=
endif
# MAKEFLAGS in the environment looks like the command line. So such a build always
# needs a version for tests, and stays out of the folders of a real one.
ifneq ($(TEST_SITE),)
ifeq ($(TEST_VERSION),)
$(error TEST_SITE needs a TEST_VERSION such as v99.0.0, because such a build must never look like a real one)
endif
endif
FOR_TESTS := $(TEST_VERSION)$(TEST_SITE)
BIN := $(if $(FOR_TESTS),.dev/test-build/bin,bin)
MODULE := github.com/acasaorg/acasa/internal
# -s -w leaves out what only a debugger reads, and halves the download.
programs:
	mkdir -p $(BIN)
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w $(if $(TEST_VERSION),-X $(MODULE)/brand.version=$(TEST_VERSION)) $(if $(TEST_VERSION),-X \
		$(MODULE)/channel.site=$(or $(TEST_SITE),none))" -o $(BIN)/ $(addprefix ./cmd/,$(PROGRAMS))

# Bundled Docker Compose v5 binary, matching compose-go in go.mod. Built per
# GOARCH into a cached path under .dev/compose so amd64 and arm64 releases never
# overwrite each other.
COMPOSE_VERSION := v5.8.1
.PHONY: compose
compose:
	@arch=$$(go env GOARCH); \
	cached=".dev/compose/acasa-compose-$$arch"; \
	mkdir -p .dev/compose $(BIN); \
	if [ ! -f "$$cached" ] || [ tools/compose/go.mod -nt "$$cached" ] || [ tools/compose/go.sum -nt "$$cached" ]; then \
		(cd tools/compose && GOWORK=off CGO_ENABLED=0 go build -trimpath \
			-ldflags "-s -w -X github.com/docker/compose/v5/internal.Version=$(COMPOSE_VERSION)" \
			-o "$(CURDIR)/$$cached" github.com/docker/compose/v5/cmd); \
	fi; \
	cp "$$cached" "$(BIN)/acasa-compose"

# restic for backups, from its source. Like Compose, one for each processor.
.PHONY: restic
restic:
	@cached="$(CURDIR)/.dev/restic/acasa-restic-$$(go env GOARCH)"; \
	mkdir -p .dev/restic $(BIN); \
	if [ ! -f "$$cached" ] || [ tools/restic/go.mod -nt "$$cached" ] || [ tools/restic/go.sum -nt "$$cached" ] || [ mise.toml -nt "$$cached" ]; then \
		(cd tools/restic && GOWORK=off CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' \
			-o "$$cached" github.com/restic/restic/cmd/restic); \
	fi; \
	cp "$$cached" "$(BIN)/acasa-restic"

# Remote access through Tailscale or a Headscale server, which has a module of its own.
.PHONY: tailscale
tailscale:
	mkdir -p $(BIN)
	cd providers/tailscale && CGO_ENABLED=0 go build -trimpath -tags ts_omit_logtail -ldflags '-s -w' \
		-o "$(CURDIR)/$(BIN)/" ./cmd/acasa-provider-tailscale

# The same for the tests.
RESTIC := bin/acasa-restic
$(RESTIC): tools/restic/go.mod tools/restic/go.sum mise.toml
	GOARCH= $(MAKE) restic BIN=bin

# An archive for the installer, for this processor or with GOARCH=arm64. One
# for tests goes to another folder, so nobody installs it by mistake.
RELEASES := $(if $(FOR_TESTS),.dev/releases,dist)
.PHONY: release
release: build compose restic tailscale
	mkdir -p $(RELEASES)
	echo "$(or $(TEST_VERSION),$$(go version -m $(BIN)/acasa | awk '$$1 == "mod" {print $$3}'))" > $(RELEASES)/version
	tar --owner=0 --group=0 --sort=name --mtime="@$$(git log -1 --format=%ct)" --transform='s,^,acasa/,' -czf $(RELEASES)/acasa$(addprefix -,$(TEST_VERSION))-linux-$$(go env GOARCH).tar.gz \
		-C $(BIN)/.. $(addprefix bin/,$(PROGRAMS) acasa-compose acasa-restic acasa-provider-tailscale) -C $(CURDIR)/install units -C $(CURDIR)/$(RELEASES) version

# What a first installation needs: install.sh, and an archive for each processor.
# Their checksums are in the script, so it fits only to them. The script belongs on
# the branch "releases", and the archives to the release on GitHub.
SITE := $(or $(TEST_SITE),$(if $(TEST_VERSION),,https://github.com/acasaorg/acasa/releases/download))
SCRIPT := $(or $(TEST_SITE),https://raw.githubusercontent.com/acasaorg/acasa/refs/heads/releases)
SITE_FOLDER := $(RELEASES)/site
PROCESSORS := amd64 arm64
.PHONY: install-script
install-script:
	$(if $(SITE),,$(error a version for tests needs TEST_SITE, too))
	for processor in $(PROCESSORS); do GOARCH=$$processor $(MAKE) release; done
	version="$$(cat $(RELEASES)/version)"; mkdir -p "$(SITE_FOLDER)/$$version"; \
	fill=(-e "s|@VERSION@|$$version|g" -e "s|@SITE@|$(SITE)|g" -e "s|@SCRIPT@|$(SCRIPT)|g"); \
	for processor in $(PROCESSORS); do \
		archive="$(SITE_FOLDER)/$$version/acasa-$$version-linux-$$processor.tar.gz"; \
		cp "$(RELEASES)/acasa$(addprefix -,$(TEST_VERSION))-linux-$$processor.tar.gz" "$$archive"; \
		fill+=(-e "s|@SHA256_$${processor^^}@|$$(sha256sum "$$archive" | cut -d' ' -f1)|g"); \
	done; \
	fill+=(-e 's|@SHA256_[A-Z0-9]*@||g'); \
	sed "$${fill[@]}" install/install.sh > $(SITE_FOLDER)/install.sh
	! grep -E '@[A-Z0-9_]+@' $(SITE_FOLDER)/install.sh

# Only the owner runs these, in a terminal. They ask before anything goes out.
# A version needs a tag, and docs/news/<version>/en.txt. arm64 waits for a test on a
# real computer, so its archive stays here. docs/architecture/releases.md has the steps.
.PHONY: publish publish-apps withdraw block-app
publish: PROCESSORS := amd64
publish:
	rm -rf $(SITE_FOLDER)
	$(MAKE) install-script PROCESSORS="$(PROCESSORS)"
	go run ./internal/publish/tool -version "$$(cat $(RELEASES)/version)" -site $(SITE_FOLDER) -from "$(FROM)"
publish-apps:
	$(if $(APPS),,$(error which apps? For example: make publish-apps APPS="uptime-kuma"))
	rm -rf .dev/apps-to-publish
	git clone --quiet --depth=1 --branch main https://github.com/acasaorg/acasa-apps .dev/apps-to-publish
	$(MAKE) -C .dev/apps-to-publish index
	go run ./internal/publish/tool -apps "$(APPS)" -bundle .dev/apps-to-publish/dist/catalogue.json
withdraw:
	go run ./internal/publish/tool -withdraw "$(VERSION)"
block-app:
	go run ./internal/publish/tool -block "$(APP)@$(VERSION)" -reason "$(REASON)"

$(WEB_READY): web/bun.lock web/package.json web/client-generator/package.json
	bun install --cwd web --frozen-lockfile
	touch $@

# ---- Development ----

.PHONY: dev dev-api dev-host dev-web
dev: $(WEB_READY)
	mkdir -p .dev
	$(MAKE) -j3 dev-api dev-host dev-web

dev-api:
	watchexec --restart --exts go,json --ignore 'web/src/**' -- go run ./cmd/acasad --fake --database $(CURDIR)/.dev/acasa.db --host-socket .dev/hostd.sock

dev-host:
	watchexec --restart --exts go -- go run ./cmd/acasa-hostd --fake --socket .dev/hostd.sock --dir .dev/hostd

dev-web:
	$(WEB) dev

# Stops a push with a huge commit or a link to an AI chat, in every worktree of
# this clone. Run it again when the hook changes.
.PHONY: hooks
hooks:
	python3 tools/git-hooks/pre-push --install

# ---- Generated files ----

.PHONY: generate
generate: $(WEB_READY)
	sqlc generate
	buf generate
	go run ./internal/api/openapi > api/openapi.json
	$(WEB) generate
	cd web && bun tokens.ts src/tokens.css
	cd web && bun icons.ts src/ui/symbols.ts

# Loads the texts from a local copy of the translations.
TEXTS := ../acasa-translations
.PHONY: texts
texts:
	bun web/texts.ts $(TEXTS)

# ---- Virtual machines ----

# One scenario on one system: make vm-test T=TestMachine VM=debian-13
# Tests run on Debian 13 alone. Before a release also on the other supported
# system: make vm-test VM='$(SUPPORTED)'. Two run at the same time, and each
# needs 1 GB of memory. acasa installs on the OTHERS too, and this shows whether
# it still does: make vm-test T='TestScript|TestUpdate$$' VM='$(OTHERS)'
VM := debian-13
SUPPORTED := debian-13 ubuntu-26.04
OTHERS := debian-12 ubuntu-24.04 fedora-44 almalinux-9 almalinux-10 opensuse-16 arch
T := .
# Only for the tests of remote access.
HEADSCALE := v0.29.9
.PHONY: vm-test
vm-test:
	$(MAKE) release TEST_VERSION=v99.1.0 TEST_SITE=http://127.0.0.1:9000
	$(MAKE) install-script TEST_VERSION=v99.0.0 TEST_SITE=http://127.0.0.1:9000
	CGO_ENABLED=0 go build -o .dev/releases/ ./internal/channel/testsite
	$(MAKE) release
	$(MAKE) restic
	CGO_ENABLED=0 go build -trimpath -o .dev/backup-test ./test/vm/backup
	CGO_ENABLED=0 go build -trimpath -o .dev/appctl-test ./test/vm/appctl
	cd providers/tailscale && CGO_ENABLED=0 go build -trimpath -tags ts_omit_logtail -o "$(CURDIR)/.dev/vm-tools/" ./cmd/visitor
	GOBIN="$(CURDIR)/.dev/vm-tools" CGO_ENABLED=0 go install github.com/juanfont/headscale/cmd/headscale@$(HEADSCALE)
	go test ./test/vm -list '$(T)' | grep ^Test || { echo "no scenario is called $(T)"; exit 1; }
	$(MAKE) -k -j2 --output-sync=target $(addprefix vm-on-,$(VM))
vm-on-%:
	ACASA_VM="$*" go test ./test/vm -count=1 -timeout 50m -v -run '$(T)'

# ---- Checks ----

# Go modules of their own. Each command for Go runs in them too.
MODULES := . sdk providers/wireguard providers/tailscale providers/pangolin providers/netbird
in-modules = for m in $(MODULES); do (cd "$$m" && GOWORK=off $(1)) || exit 1; done

CHECKS := check-go-format check-go-lint check-go-test check-go-modules check-proto \
	check-web-format check-web-lint check-web-types check-web-test check-web-build \
	check-generated check-queries check-links check-merged check-secrets check-agent-block check-push-hook check-changed-plan check-licenses check-shell

.PHONY: check check-changed race $(CHECKS)
check: $(WEB_READY)
	$(MAKE) -j4 --output-sync=target $(CHECKS)

# Only what your changes can affect, while you work. Before a push, run check.
check-changed: $(WEB_READY) $(RESTIC)
	tools/check-changed.py

check-agent-block:
	python3 .agents/block-disk-commands.py --test
check-push-hook:
	python3 tools/git-hooks/pre-push --test
check-changed-plan:
	python3 tools/check-changed.py --test
check-licenses: $(WEB_READY)
	@mkdir -p .dev/licenses
	@lists=; for m in $(MODULES); do \
		list=.dev/licenses/$$(echo "$$m" | tr / -).json; lists=$$lists,$$list; \
		(cd "$$m" && GOWORK=off go list -deps -test -json ./...) > $$list || exit 1; \
	done; \
	(cd tools/compose && GOWORK=off go list -deps -json github.com/docker/compose/v5/cmd) > .dev/licenses/tools-compose.json; \
	lists=$$lists,.dev/licenses/tools-compose.json; \
	go run ./tools/check-licenses -root . -go-modules "$${lists#,}"
check-go-format:
	$(call in-modules,golangci-lint fmt --diff)
check-go-lint:
	$(call in-modules,golangci-lint run)
check-go-test: $(RESTIC)
	$(call in-modules,go test ./...)
check-go-modules:
	$(call in-modules,go mod tidy -diff)
	cd tools/restic && GOWORK=off go mod tidy -diff && GOWORK=off go mod verify
	cd tools/compose && GOWORK=off go mod tidy -diff && GOWORK=off go mod verify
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
	rm -rf .dev/generated/proto
	go run ./internal/api/openapi > .dev/generated/openapi.json
	CLIENT_OUT=../../.dev/generated/client $(WEB) generate > /dev/null
	cd web && bun tokens.ts ../.dev/generated/tokens.css
	cd web && bun icons.ts ../.dev/generated/symbols.ts
	bun web/texts.ts --check
	buf generate --output .dev/generated/proto
	diff -u api/openapi.json .dev/generated/openapi.json && diff -ru web/src/api .dev/generated/client \
		&& diff -u web/src/tokens.css .dev/generated/tokens.css \
		&& diff -u web/src/ui/symbols.ts .dev/generated/symbols.ts \
		&& diff -ru -x redact.go -x redact_test.go internal/hostd/hostdv1 .dev/generated/proto/internal/hostd/hostdv1 \
		&& diff -ru -x redact.go -x redact_test.go sdk/remoteaccess/v1alpha1 .dev/generated/proto/sdk/remoteaccess/v1alpha1 \
		|| { echo 'Generated files are out of date. Run "make generate" and commit the result.'; exit 1; }

# Compares the committed queries with what sqlc would write.
check-queries:
	sqlc diff

# install.sh runs in whatever sh a server has.
check-shell:
	shellcheck --shell=sh --enable=all --exclude=SC2250,SC2310,SC2312 install/install.sh
check-links:
	lychee --offline --include-fragments --no-progress --exclude-path node_modules '**/*.md'
# What git leaves in a file when two changes don't fit together.
check-merged:
	! git grep -nE '^(<{7}|>{7}|[|]{7}) '
check-secrets:
	betterleaks git --redact --ignore-file .betterleaksignore .

# Everything that a pull request has to pass, on your own computer. Some minutes.
.PHONY: verify
verify:
	$(MAKE) check
	$(MAKE) check-contracts
	$(MAKE) race
	$(MAKE) e2e
	GOARCH=arm64 CGO_ENABLED=0 go build -o /dev/null ./cmd/...
	cd providers/wireguard && GOARCH=arm64 CGO_ENABLED=0 go build ./...
	cd providers/tailscale && GOARCH=arm64 CGO_ENABLED=0 go build -tags ts_omit_logtail ./...
	cd providers/pangolin && GOARCH=arm64 CGO_ENABLED=0 go build ./...
	cd providers/netbird && GOWORK=off GOARCH=arm64 CGO_ENABLED=0 go build ./...
	git diff --quiet "$$(git merge-base origin/main HEAD)" -- $(SYSTEM) || $(MAKE) vm-test

# A change to one of these is tried in the virtual machines. Add new packages that run on the server as root or at the start.
SYSTEM := cmd db install proto test/vm tools/compose tools/restic go.mod go.sum mise.toml Makefile $(addprefix internal/,accounts api apps backup brand catalogue channel database doctor files gateway hostd \
	installer jobs live metrics network notifications password platform release selfupdate service storage updates)

# Slower. Uses Chrome, or Firefox where there is no Chrome.
.PHONY: e2e
e2e: build
	$(MAKE) programs BIN=.dev/e2e-bin PROGRAMS="acasad acasa-hostd" TEST_VERSION=v98.0.0 TEST_SITE=http://127.0.0.1:9
	go build -o .dev/e2e-bin/ ./internal/channel/testsite
	E2E_FIREFOX="$$([ -e /opt/google/chrome/chrome ] || command -v firefox)" $(WEB) e2e --trace off

# Slower. Needs a C compiler.
.PHONY: race
race: $(RESTIC)
	$(call in-modules,CGO_ENABLED=1 go test -race ./...)

# Checks that api/openapi.json and proto/ make no breaking changes relative to BASE.
BASE ?= origin/main
export BASE
.PHONY: check-contracts
check-contracts:
	@base_sha="$$(git rev-parse --verify --end-of-options "$${BASE}^{commit}")" || { echo "Base ref '$${BASE}' not found."; exit 1; }; \
	merge_base="$$(git merge-base "$$base_sha" HEAD)" || { echo "Could not find merge-base for '$${BASE}'."; exit 1; }; \
	failed=0; \
	if git cat-file -e "$${merge_base}:api/openapi.json" 2>/dev/null; then \
		tmp="$$(mktemp)"; \
		trap 'rm -f "$$tmp"' EXIT; \
		git show "$${merge_base}:api/openapi.json" > "$$tmp"; \
		go run ./internal/api/openapi -breaking "$$tmp" api/openapi.json || failed=1; \
	fi; \
	buf breaking --against ".git#ref=$${merge_base}" || failed=1; \
	exit "$$failed"
