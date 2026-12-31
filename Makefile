# Local build and test tasks. Release archives are built by GoReleaser from
# .goreleaser.yaml; everything here runs on the machine you are on.

GO ?= $(shell command -v go 2>/dev/null || echo /usr/local/go/bin/go)
BIN := oneagent

# Build for the machine that runs the binary, not for the toolchain that builds
# it: an amd64 Go in /usr/local/go on Apple Silicon would otherwise produce an
# amd64 binary that runs under Rosetta and costs battery for nothing.
HOSTARCH := $(shell uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')
GOARCH ?= $(HOSTARCH)
CGO_ENABLED ?= 0
# app/desktop asks for a newer Go than some hosts have installed; let the
# toolchain fetch it instead of failing the build.
GOTOOLCHAIN ?= auto
export GOARCH CGO_ENABLED GOTOOLCHAIN

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo devel)
LDFLAGS := -X github.com/AllenXu93/oneAgent/app/cli.versionStamp=$(VERSION)

.PHONY: build install test race vet fmt desktop web build-web

build:
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/oneagent

# The Go embed step must run after Vite has produced the client.
web:
	npm --prefix app/web ci --ignore-scripts
	npm --prefix app/web run build
	test -s gateway/webdist/index.html

build-web: web
	$(MAKE) build

install:
	$(GO) install -trimpath -ldflags '$(LDFLAGS)' ./cmd/oneagent

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -l -w $$(git ls-files '*.go')

desktop:
	cd app/desktop && $(GO) build ./... && $(GO) test ./...
