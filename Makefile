PREFIX ?= $(HOME)/.local

.PHONY: all ui build install test test-projects vet demo clean

# Embed only after Vite finishes, including under make -j.
all: ui
	$(MAKE) build

ui:
	cd frontend && npm ci && npm run build

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -o bin/tessera ./cmd/tessera

install: build
	mkdir -p "$(DESTDIR)$(PREFIX)/bin"
	install -m 755 bin/tessera "$(DESTDIR)$(PREFIX)/bin/tessera"

test:
	go test -race -v ./cmd/... ./internal/...

test-projects: build
	scripts/check-public-projects.sh

vet:
	go vet ./cmd/... ./internal/...

demo: build
	./bin/tessera demo

clean:
	rm -f bin/tessera bin/release/tessera-linux-* bin/release/tessera-darwin-* bin/release/tessera-windows-*.exe
