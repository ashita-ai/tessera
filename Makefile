ifeq ($(origin PREFIX),undefined)
PREFIX := $(value HOME)/.local
endif

.PHONY: all ui build install test test-ui test-browser test-client test-projects test-agent-projects test-route-behavior vet demo clean

# Embed only after Vite finishes, including under make -j.
all: ui
	$(MAKE) build

ui:
	cd frontend && npm ci && npm run build

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -o bin/tessera ./cmd/tessera

# Preserve literal dollar signs and quotes in user-supplied install paths.
install: export TESSERA_BINDIR := $(value DESTDIR)$(value PREFIX)/bin
install:
	@test -f internal/ui/dist/index.html || $(MAKE) ui
	$(MAKE) build
	mkdir -p "$$TESSERA_BINDIR"
	install -m 755 bin/tessera "$$TESSERA_BINDIR/tessera"

test:
	go test -race -v ./cmd/... ./internal/...

test-ui:
	cd frontend && npm run lint && npm run typecheck && npm test

test-browser: all
	node frontend/browser/bookshop.mjs
	node frontend/browser/release.mjs
	node frontend/browser/last-page.mjs
	node frontend/browser/confirmation.mjs
	node frontend/browser/consumer.mjs
	node frontend/browser/usage.mjs

test-client: build
	node --experimental-strip-types scripts/check-client.mjs

test-projects: build
	scripts/check-public-projects.sh

test-agent-projects: build
	node scripts/check-agent-projects.mjs

test-route-behavior: build
	node scripts/check-route-behavior.mjs

vet:
	go vet ./cmd/... ./internal/...

demo: build
	./bin/tessera demo

clean:
	rm -f bin/tessera bin/release/tessera-linux-* bin/release/tessera-darwin-* bin/release/tessera-windows-*.exe
