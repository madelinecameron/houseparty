VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)
BIN := bin/houseparty

# Where `make install` puts the binary.
#
# Not GOBIN. mise points GOBIN at its own toolchain bin, which sits behind
# ~/.local/bin on PATH, so `go install` wrote a copy that a months-old binary
# earlier on PATH silently shadowed — `dev init` kept generating a pre-stack-hint
# scaffold long after the feature landed. Installing to an explicit prefix is
# what makes `make install` mean the binary you get when you type `houseparty`.
PREFIX ?= $(HOME)/.local
BINDIR := $(PREFIX)/bin

# ../go.work wires together local workplace modules but deliberately does not
# use this module. Go still discovers that workspace by walking parent
# directories, which makes this module's commands fail before they can honor
# go.mod. Opting out keeps builds pinned to published dependencies.
export GOWORK := off

.PHONY: all build install test race vet fmt lint clean run tidy

all: build

build:
	go build -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/houseparty

install: build
	@mkdir -p $(BINDIR)
	install -m 0755 $(BIN) $(BINDIR)/houseparty
	@echo "installed $(BINDIR)/houseparty ($(VERSION))"
	@found=$$(command -v houseparty 2>/dev/null); \
	if [ -n "$$found" ] && [ "$$found" != "$(BINDIR)/houseparty" ]; then \
		echo; \
		echo "warning: PATH resolves houseparty to $$found"; \
		echo "         that copy shadows the one just installed — remove it or fix PATH order"; \
	fi

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

# gofmt + vet + tests, the pre-commit gate.
lint: fmt vet test

tidy:
	go mod tidy

clean:
	rm -rf bin dist

# Quick demo against the bundled example registry.
run: build
	HOUSEPARTY_NO_COLOR=1 $(BIN) --registry examples/registry ls

# --- the development contract -------------------------------------------------
#
# `houseparty dev contract` explains what each verb must guarantee. houseparty is
# a CLI and an MCP server over stdio, not a service: there is no port to poll and
# no process this Makefile owns, so an `up` that backgrounded something would be
# theatre. What `up` can honestly prove is what actually breaks — that the binary
# builds, and that it can read and validate a registry end to end. It does that
# against the bundled example registry, so `up` works on a machine that has never
# been configured, and then against the real registry when one is present.
#
# `status` answers whether this machine is configured to reach a registry at all,
# with the exit code as the answer. `url` prints the registry's git origin: the
# registry is the address that means something here, and printing a localhost URL
# that never answers would be worse than printing nothing.

DEV_LOG ?= .dev/houseparty.log
EXAMPLE_REGISTRY := examples/registry

.PHONY: up down nuke logs status url help verify verify-full

## up: build, and prove the CLI reads and validates a registry end to end
up: build
	@mkdir -p .dev
	@{ \
		echo "== example registry =="; \
		HOUSEPARTY_NO_COLOR=1 $(BIN) --registry $(EXAMPLE_REGISTRY) validate; \
		HOUSEPARTY_NO_COLOR=1 $(BIN) --registry $(EXAMPLE_REGISTRY) ls; \
	} 2>&1 | tee $(DEV_LOG); test $${PIPESTATUS[0]} -eq 0 || exit 1
	@reg=$$(HOUSEPARTY_NO_COLOR=1 $(BIN) config 2>/dev/null | sed -n 's/^registry_path[[:space:]][[:space:]]*//p'); \
	if [ -n "$$reg" ] && [ -d "$$reg" ]; then \
		echo "== configured registry ($$reg) ==" | tee -a $(DEV_LOG); \
		HOUSEPARTY_NO_COLOR=1 $(BIN) validate 2>&1 | tee -a $(DEV_LOG); \
	else \
		echo "no configured registry yet — run: $(BIN) config init" | tee -a $(DEV_LOG); \
	fi
	@echo "houseparty up"

## down: nothing to stop — houseparty is a CLI and a stdio MCP server
down:
	@echo "houseparty runs per-invocation; there is no process to stop"

## nuke: drop the build output and the local run log
nuke: down clean
	@rm -rf .dev
	@echo "cleared .dev"

## logs: output of the last run, bounded and not following
logs:
	@test -f $(DEV_LOG) && tail -n 200 $(DEV_LOG) || echo "no run yet ($(DEV_LOG)) — run: make up"

## status: whether this machine can reach a registry; exit code is the answer
status: build
	@reg=$$(HOUSEPARTY_NO_COLOR=1 $(BIN) config 2>/dev/null | sed -n 's/^registry_path[[:space:]][[:space:]]*//p'); \
	if [ -z "$$reg" ]; then echo "no registry configured — run: $(BIN) config init"; exit 1; fi; \
	if [ ! -d "$$reg" ]; then echo "registry_path $$reg does not exist"; exit 1; fi; \
	HOUSEPARTY_NO_COLOR=1 $(BIN) validate >/dev/null 2>&1 \
		&& echo "registry $$reg validates" \
		|| { echo "registry $$reg does not validate"; exit 1; }

## url: the git origin of the registry this machine reads
url:
	@reg=$$(HOUSEPARTY_NO_COLOR=1 $(BIN) config 2>/dev/null | sed -n 's/^registry_path[[:space:]][[:space:]]*//p'); \
	if [ -n "$$reg" ] && [ -d "$$reg" ]; then \
		git -C "$$reg" remote get-url origin 2>/dev/null || echo "$$reg (no git origin)"; \
	else \
		echo "no registry configured — run: $(BIN) config init"; \
	fi

# --- verify --------------------------------------------------------------------
#
# `make verify` is the one answer to "is this change shippable": exit 0 means
# yes. It runs with no TTY and writes .verify/summary.md (one row per step) with
# each step's log and the test coverage next to it. `make verify-full` adds the
# race detector, which is the slow suite here.
#
# houseparty needs no database and listens on no port, so DATABASE_URL and PORT
# are not read. The smoke step runs the built binary against the example
# registry with its own HOUSEPARTY_HOME, so it never reads this machine's config
# or the real registry. Each checkout writes only its own .verify/ and bin/, so
# runs in separate worktrees do not collide.

# The platforms built in CI. A release
# that fails to build for one of them cannot be pinned.
FLEET_PLATFORMS := darwin-arm64 darwin-amd64 linux-amd64 linux-arm64 windows-amd64

VERIFY_DIR ?= .verify
VERIFY_SUMMARY := $(VERIFY_DIR)/summary.md
SMOKE := HOUSEPARTY_NO_COLOR=1 HOUSEPARTY_HOME=$(CURDIR)/$(VERIFY_DIR)/home $(BIN) --registry $(EXAMPLE_REGISTRY)

# $(call verify_step,name,command): run command with its output in
# .verify/<name>.log, add a summary row, and stop on failure.
define verify_step
	@start=$$(date +%s); \
	if ( $(2) ) >$(VERIFY_DIR)/$(1).log 2>&1 </dev/null; then res=pass; else res=fail; fi; \
	printf '| %s | %s | %ss |\n' '$(1)' "$$res" "$$(( $$(date +%s) - start ))" >>$(VERIFY_SUMMARY); \
	echo "$$res  $(1)"; \
	if [ "$$res" = fail ]; then \
		tail -n 60 $(VERIFY_DIR)/$(1).log; \
		echo "verify: step '$(1)' failed; log in $(VERIFY_DIR)/$(1).log, summary in $(VERIFY_SUMMARY)"; \
		exit 1; \
	fi
endef

define verify_reset
	@rm -rf $(VERIFY_DIR) && mkdir -p $(VERIFY_DIR)/home
	@printf '| step | result | time |\n| --- | --- | --- |\n' >$(VERIFY_SUMMARY)
endef

define verify_fast
	$(call verify_step,deps,go mod download && go mod verify && go mod tidy -diff)
	$(call verify_step,fmt,out=$$(gofmt -l $$(git ls-files -co --exclude-standard '*.go')); test -z "$$out" || { echo "not gofmt-clean:"; echo "$$out"; exit 1; })
	$(call verify_step,vet,go vet ./...)
	$(call verify_step,test,go test -coverprofile=$(VERIFY_DIR)/coverage.out ./...)
	$(call verify_step,build,go build -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/houseparty)
	$(call verify_step,cross,for p in $(FLEET_PLATFORMS); do GOOS=$${p%-*} GOARCH=$${p#*-} CGO_ENABLED=0 go build -o /dev/null ./cmd/houseparty || exit 1; done)
	$(call verify_step,smoke,$(SMOKE) validate && $(SMOKE) ls && $(SMOKE) deploy acme dev --all --dry-run)
endef

## verify: fast gate (deps, fmt, vet, test, build, cross, smoke); writes .verify/summary.md
verify:
	$(verify_reset)
	$(verify_fast)
	@echo "verify passed; summary in $(VERIFY_SUMMARY)"

## verify-full: verify plus the race detector
verify-full:
	$(verify_reset)
	$(verify_fast)
	$(call verify_step,race,go test -race ./...)
	@echo "verify-full passed; summary in $(VERIFY_SUMMARY)"

## help: list targets
help:
	@grep -hE '^## ' $(MAKEFILE_LIST) | sed 's/^## //' | awk -F': ' '{printf "  \033[1m%-8s\033[0m %s\n", $$1, $$2}'
