.PHONY: all build test bench coverage clean lint cross buildall

BINARY_NAME := mcp-commands
VERSION ?= 0.13.0
LDFLAGS := -X main.serverVersion=$(VERSION)

all: test lint build

build:
	@echo "Compiling $(BINARY_NAME) v$(VERSION)..."
	go build -ldflags "$(LDFLAGS)" -o dist/$(BINARY_NAME) .

test:
	@echo "Running tests..."
	go test -v

coverage:
	@echo "Measuring coverage..."
	go test ./... -coverprofile=coverage.out
	go tool cover -func=coverage.out

bench:
	@echo "Running benchmarks..."
	go test -run XXX -bench . -benchmem .

lint:
	@echo "Running linter..."
	go vet

clean:
	@echo "Cleaning..."
	@rm -rf dist
	go clean

# GOOS/GOARCH pairs for buildall (local convenience; releases are built by
# goreleaser, see .goreleaser.yaml).
PLATFORMS := linux-amd64 linux-arm64 darwin-amd64 darwin-arm64 windows-amd64

buildall: clean
	@echo "Cross-compiling $(BINARY_NAME) v$(VERSION)..."
	@set -e; for p in $(PLATFORMS); do \
		os=$$(echo $$p | cut -d- -f1); arch=$$(echo $$p | cut -d- -f2); \
		ext=""; if [ "$$os" = windows ]; then ext=.exe; fi; \
		echo "  $$os/$$arch"; \
		mkdir -p dist/$$p; \
		GOOS=$$os GOARCH=$$arch go build -ldflags "$(LDFLAGS)" -o dist/$$p/$(BINARY_NAME)$$ext .; \
	done
