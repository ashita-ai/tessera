.PHONY: all ui build test test-projects vet demo clean

all: ui build

ui:
	cd frontend && npm ci && npm run build

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -o bin/tessera ./cmd/tessera

test:
	go test -race -v ./cmd/... ./internal/...

test-projects: build
	scripts/check-public-projects.sh

vet:
	go vet ./cmd/... ./internal/...

demo: build
	./bin/tessera demo

clean:
	rm -rf bin/ tessera.db tessera.db-wal tessera.db-shm
