SHELL   := /bin/bash
BIN     := bin/delta-agent
WEB     := web
DIST    := internal/api/dist
# The semver `delta-agent version` prints: the tag, or the next patch's
# pre-release between tags (scripts/version.sh). A release takes its tag's.
VERSION := $(shell scripts/version.sh 2>/dev/null || echo 0.0.0-dev)

.PHONY: all build web deps test race race-changed vet fmt doctor run clean verify verify-docs check-private docs smoke pricing cross messages config-docs compat compat-latest agent-compat audit audit-go audit-web release

all: build

deps:
	cd $(WEB) && npm ci --no-audit --no-fund

web: deps
	cd $(WEB) && npm run build
	mkdir -p $(DIST)
	find $(DIST) -mindepth 1 -maxdepth 1 ! -name .gitkeep -exec rm -rf {} +
	cp -r $(WEB)/dist/. $(DIST)/
	scripts/notices.sh

build: web
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o $(BIN) ./cmd/delta-agent

build-go:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags="-X main.version=$(VERSION)" -o $(BIN) ./cmd/delta-agent

# Checks the user documentation: the pages docs/site.json lists, their links,
# anchors and images. make test does too. The website is built elsewhere
# (docs/development.md, "The public website").
docs:
	go test -count=1 ./internal/docscheck

# -trimpath keeps the checkout's directory out of Go's cache keys, so a
# package that is identical in another worktree reuses that compile and,
# unless its tests read checkout files or a variable that differs per task
# (PATH does), that test result. The timeout is per package and stands in for
# Go's 10 minutes, which internal/orchestrator can pass on a busy machine; the
# race targets use the same 20.
test:
	scripts/test.sh

# -race turns on -d=checkptr for every package. In modernc.org/sqlite, which
# is C transpiled to Go, that check runs on nearly every pointer conversion and
# was over a third of the CPU of store-backed race tests (internal/orchestrator
# took ~18 minutes, near the 20m timeout). RACEFLAGS turns checkptr off for
# modernc.org only; our packages keep checkptr and all of them keep -race.
RACEFLAGS := -race -trimpath -gcflags='modernc.org/...=-d=checkptr=0'

# The full race suite takes tens of minutes. AGENTS.md says when it is needed;
# race-changed covers only the packages this branch changed.
race:
	go test $(RACEFLAGS) -count=1 -timeout 20m -p 1 ./...

race-changed:
	@pkgs="$$(scripts/changed-packages.sh)" || exit 1; \
	if [ -z "$$pkgs" ]; then echo "race-changed: no Go package changed"; exit 0; fi; \
	echo "race-changed:" $$pkgs; \
	go test $(RACEFLAGS) -timeout 20m -p 1 $$pkgs

# The garbage collection target of the compiler in targets that build but run
# no tests. One process compiles a package with its tests, so the largest
# package sets the peak memory of a build, and fewer parallel builds (-p,
# GOMAXPROCS) do not lower it. Collecting sooner does, for some CPU time.
# On a machine with memory to spare: make vet BUILD_GOGC=100 (Go's default).
BUILD_GOGC ?= 25

# vet compiles every package with its tests. -trimpath as in test, so a test
# after it takes those packages from Go's cache instead of compiling again.
vet:
	GOGC=$(BUILD_GOGC) go vet -trimpath ./...

# Writes the server's messages (internal/i18n Define calls) into the panel's
# catalogue, web/src/i18n/messages/en.json, as its server.* entries.
messages:
	DELTA_AGENT_UPDATE_MESSAGES=1 go test -count=1 -run '^TestServerMessages$$' ./cmd/delta-agent

# Writes docs/configuration.md from internal/config's schema (the same source
# as the commented default config.toml and config check).
config-docs:
	DELTA_AGENT_UPDATE_CONFIG=1 go test -count=1 -run '^TestConfigurationReference$$' ./internal/config

# Writes docs/compatibility.md and the README's table of agent platforms from
# internal/agentcheck's tested ranges and the versions
# internal/prompt/testdata/{fixtures,latest}.json record.
compat:
	DELTA_AGENT_UPDATE_COMPAT=1 go test -count=1 -run '^TestCompatibilityMatrix$$' ./internal/prompt

# Looks up each agent CLI's latest release first (network), for the README's
# "Latest release" column.
compat-latest:
	scripts/agent-latest.sh
	$(MAKE) compat

# Tries the latest release of each agent CLI against Delta Agent, as the
# scheduled pipeline job does (scripts/agent-compat.sh).
agent-compat:
	scripts/agent-compat.sh

# Known vulnerabilities in the dependencies, as the pipelines check them; needs
# the network. govulncheck fails on any vulnerability whose code Delta Agent
# calls, on each system a release is built for. npm fails on a high or
# critical finding and only shows lower ones.
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.11.0

audit: audit-go audit-web

audit-go:
	@set -e; bin=$$(mktemp -d); trap 'rm -rf "$$bin"' EXIT; \
	GOBIN="$$bin" go install $(GOVULNCHECK); \
	for os in linux darwin; do \
		echo "govulncheck: $$os"; \
		GOOS=$$os CGO_ENABLED=0 "$$bin/govulncheck" ./...; \
	done

audit-web:
	cd $(WEB) && npm audit --package-lock-only --audit-level=high

fmt:
	gofmt -w internal cmd

doctor: build-go
	./$(BIN) doctor

run: build-go
	./$(BIN) serve

# Refuses private ticket ids and names in the tree, by the deny file kept
# outside it; passes when there is none (scripts/check-private.sh).
check-private:
	scripts/check-private.sh

verify: check-private vet test build
	@echo "verify: ok"

# The checks for a change to documentation alone (scripts/docs-only.sh), which
# CI runs in place of the full ones: private text, the docs' links, and the
# tests that read a documentation file. Add a new one of those here; the last
# two commands read docs/glossary.md, which the UI's Help shows.
DOCS_TESTS := TestReleaseNotes TestChangelogEntriesAreValid TestOutboundInventory TestServerEventTypesMatchBrowser TestUpdatesWhatsNewRoutes TestConfigurationReference TestCompatibilityMatrix
DOCS_TEST_PACKAGES := . ./cmd/delta-agent ./internal/api ./internal/config ./internal/prompt
empty :=
space := $(empty) $(empty)

verify-docs: check-private docs deps
	go test -trimpath -count=1 -run '^($(subst $(space),|,$(DOCS_TESTS)))$$' $(DOCS_TEST_PACKAGES)
	cd $(WEB) && node --test scripts/i18n.test.mjs
	cd $(WEB) && npm run i18n:check
	@echo "verify-docs: ok"

# Cross-compile the binary and vet every package (tests included) for the
# non-Linux targets, so a Unix-only syscall in shared code fails here instead
# of on someone's Windows or macOS machine. A cold cross-build cache took
# about 14 minutes here, so this stays out of test and verify.
CROSS_GOOS := windows darwin

cross:
	@set -e; for os in $(CROSS_GOOS); do \
		echo "cross: $$os"; \
		GOOS=$$os GOARCH=amd64 GOGC=$(BUILD_GOGC) CGO_ENABLED=0 go build -trimpath -o /dev/null ./cmd/delta-agent; \
		GOOS=$$os GOARCH=amd64 GOGC=$(BUILD_GOGC) CGO_ENABLED=0 go vet ./...; \
	done
	@echo "cross: ok"

# The release files (binaries for Linux and macOS, SHA256SUMS, install.sh,
# the Homebrew formula) in release/, as the pipeline builds them for a tag:
# make release, or make release RELEASE=v1.4.2 on that tag's commit.
release:
	scripts/release.sh build $(RELEASE)

smoke: build-go
	./scripts/smoke.sh

# Refresh the model price snapshot built into the binary from models.dev.
pricing:
	go generate ./internal/pricing

clean:
	rm -rf bin release $(DIST)/assets
