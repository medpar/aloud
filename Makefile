VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
BUN ?= bun

# One program with everything inside.
build: ui
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o vocero ./cmd/vocero

# The web app, into internal/web/dist.
ui: ui/node_modules
	cd ui && $(BUN) build.ts

ui/node_modules: ui/bun.lock
	cd ui && $(BUN) install --frozen-lockfile && touch node_modules

# The API types the web app uses. Run it after changing the API.
types:
	go run ./cmd/vocero openapi | $(BUN) ui/types.ts

# docs/networks.md, from what the adapters say about themselves.
docs:
	go run ./internal/docs > docs/networks.md

# Sample data and simulated networks on http://localhost:4180.
demo: build
	./vocero demo

# The web app with live reload on :5173. Keep "make demo" running next to it.
dev: ui/node_modules
	cd ui && $(BUN) build.ts --dev

# Everything CI checks.
check: ui/node_modules
	test -z "$$(gofmt -l cmd internal)"
	go vet ./...
	go test ./...
	cd ui && $(BUN) x tsc --noEmit

image:
	docker build --build-arg VERSION=$(VERSION) -t ghcr.io/medpar/vocero .

.PHONY: build ui types docs demo dev check image
