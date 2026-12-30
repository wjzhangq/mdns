OS ?= $(shell go env GOOS)
ARCH ?= $(shell go env GOARCH)
OUT := bin/$(OS)-$(ARCH)
EXE := $(if $(filter windows,$(OS)),.exe,)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null)
LDFLAGS := -X github.com/wjzhangq/mdns/internal/version.Version=$(VERSION)
export CGO_ENABLED := 0

.PHONY: build build-all test vet cross-check clean e2e-systemdns

build:
	@mkdir -p $(OUT)
	GOOS=$(OS) GOARCH=$(ARCH) go build -trimpath -ldflags "$(LDFLAGS)" -o $(OUT)/mdnsd$(EXE) ./cmd/mdnsd
	GOOS=$(OS) GOARCH=$(ARCH) go build -trimpath -ldflags "$(LDFLAGS)" -o $(OUT)/mdns-cli$(EXE) ./cmd/mdns-cli
	@echo "built $(OUT)/mdnsd$(EXE) $(OUT)/mdns-cli$(EXE)"

build-all:
	$(MAKE) build OS=windows ARCH=amd64
	$(MAKE) build OS=linux ARCH=amd64
	$(MAKE) build OS=linux ARCH=arm64
	$(MAKE) build OS=darwin ARCH=arm64

# Compile-only check for every supported OS.
cross-check:
	GOOS=darwin GOARCH=arm64 go build ./...
	GOOS=linux GOARCH=amd64 go build ./...
	GOOS=linux GOARCH=arm64 go build ./...
	GOOS=windows GOARCH=amd64 go build ./...

test:
	CGO_ENABLED=0 go test ./...

vet:
	CGO_ENABLED=0 go vet ./...

# Linux only: needs root, systemd and Docker (uses --system-dns on port 53).
e2e-systemdns:
	sudo env "PATH=$$PATH" bash scripts/e2e-systemdns.sh

clean:
	rm -rf bin
