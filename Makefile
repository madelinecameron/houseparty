VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)
BIN := bin/houseparty

# Build this module independently of any parent workspace.
export GOWORK := off

.PHONY: all build install test race vet fmt lint clean run tidy

all: build

build:
	go build -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/houseparty

install:
	go install -ldflags "$(LDFLAGS)" ./cmd/houseparty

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
