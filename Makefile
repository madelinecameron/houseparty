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
