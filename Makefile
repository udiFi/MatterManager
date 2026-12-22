VERSION_FILE := $(shell tr -d '\r\n' < VERSION 2>/dev/null || echo 0.1.0)
VERSION ?= $(VERSION_FILE)
CHANNEL ?= release
GO      ?= go
BIN     ?= router-matter
LDFLAGS := -s -w -X router-matter/internal/app.Version=$(VERSION)

.PHONY: all build test vet fmt cross sidecar clean version

all: vet test build

version:
	@sh scripts/version.sh --channel $(CHANNEL) --version "$(VERSION)"

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/router-matter

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

# Cross-compile every supported router target into dist/ (see scripts/build.sh).
cross:
	VERSION=$(VERSION) ./scripts/build.sh

# Install the Matter sidecar dependencies (Node.js >= 20 required).
sidecar:
	cd matter-sidecar && npm install --omit=dev

clean:
	rm -f $(BIN) router-matter.exe
	rm -rf dist data
