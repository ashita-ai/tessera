.PHONY: all ui build test vet demo clean

all: ui build

ui:
	cd frontend && npm ci && npm run build

build:
	go build -ldflags="-s -w" -o bin/tessera ./cmd/tessera

test:
	go test -race -v ./cmd/... ./internal/...

vet:
	go vet ./cmd/... ./internal/...

demo: build
	./bin/tessera serve --db sqlite://:memory: --seed-demo

clean:
	rm -rf bin/ tessera.db tessera.db-wal tessera.db-shm
