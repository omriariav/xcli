BINARY := xcli
PKG := ./cmd/xcli
BUILD_DIR := ./bin

# Version info
VERSION ?= 0.1.0
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_DATE := $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
LDFLAGS := -ldflags "-X github.com/omriariav/xcli/cmd.Version=$(VERSION) \
	-X github.com/omriariav/xcli/cmd.Commit=$(COMMIT) \
	-X github.com/omriariav/xcli/cmd.BuildDate=$(BUILD_DATE)"

.PHONY: build install run test test-race vet lint fmt ci generate tidy clean help release-build version-preflight

## Build

build: ## Build the binary to ./bin/xcli
	go build $(LDFLAGS) -o $(BUILD_DIR)/$(BINARY) $(PKG)

install: ## Install xcli to $GOPATH/bin
	go install $(LDFLAGS) $(PKG)

run: ## Run xcli with arguments (e.g., make run ARGS="ops --group users")
	go run $(PKG) $(ARGS)

## Quality

test: ## Run unit tests
	go test ./...

test-race: ## Run tests with race detector
	go test -race ./...

vet: ## Run go vet
	go vet ./...

lint: ## Run golangci-lint
	golangci-lint run ./...

ci: build lint test ## Run the GitHub CI build, lint, and test checks

fmt: ## Format code
	gofmt -s -w .

generate: ## Re-embed the OpenAPI spec: make generate SPEC=/path/to/openapi.json[.gz]
	@if [ -z "$(SPEC)" ]; then echo "ERROR: SPEC is required (e.g. SPEC=~/.config/xcli/spec/openapi.json.gz)"; exit 1; fi
	cd internal/spec && XCLI_SPEC_SRC=$(abspath $(SPEC)) go generate .

## Release

RELEASE_DIR := $(BUILD_DIR)/release
PLATFORMS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64

version-preflight: ## Reject a VERSION override that differs from the checked-in Makefile version
	@checked_in=$$(grep -E '^VERSION \?=' Makefile | head -1 | sed 's/^VERSION ?= *//'); \
	if [ "$(VERSION)" != "$$checked_in" ]; then \
		echo "ERROR: VERSION=$(VERSION) does not match the checked-in Makefile VERSION ($$checked_in)."; \
		exit 1; \
	fi

release-build: version-preflight ## Cross-compile release binaries into ./bin/release
	@mkdir -p $(RELEASE_DIR)
	@for platform in $(PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; ext=""; \
		if [ "$$os" = "windows" ]; then ext=".exe"; fi; \
		echo "  Building $$os/$$arch..."; \
		GOOS=$$os GOARCH=$$arch CGO_ENABLED=0 go build $(LDFLAGS) -o $(RELEASE_DIR)/$(BINARY)-$$os-$$arch$$ext $(PKG) || exit 1; \
	done

## Maintenance

tidy: ## Tidy go modules
	go mod tidy

clean: ## Remove build artifacts
	rm -rf $(BUILD_DIR)

## Help

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'

.DEFAULT_GOAL := help
