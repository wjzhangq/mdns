OS ?= $(shell go env GOOS)
ARCH ?= $(shell go env GOARCH)
OUT := bin/$(OS)-$(ARCH)
GOFLAGS :=

.PHONY: build build-all test vet cross-check clean

build:
	@mkdir -p $(OUT)
	GOOS=$(OS) GOARCH=$(ARCH) go build $(GOFLAGS) -o $(OUT)/mdnsd ./cmd/mdnsd
	GOOS=$(OS) GOARCH=$(ARCH) go build $(GOFLAGS) -o $(OUT)/mdns-cli ./cmd/mdns-cli
	@echo "built $(OUT)/mdnsd $(OUT)/mdns-cli"

build-all:
	$(MAKE) build OS=darwin ARCH=arm64
	$(MAKE) build OS=darwin ARCH=amd64
	$(MAKE) build OS=linux ARCH=amd64
	$(MAKE) build OS=linux ARCH=arm64
	$(MAKE) build OS=windows ARCH=amd64

# Compile-only check for every supported OS.
cross-check:
	GOOS=darwin go build ./...
	GOOS=linux go build ./...
	GOOS=windows go build ./...

test:
	go test ./...

vet:
	go vet ./...

clean:
	rm -rf bin
