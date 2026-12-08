.PHONY: build test test-race up down clean

# GET /healthz reports the commit (internal/buildinfo); go build in a checkout records it too, -X makes it explicit
GIT_COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X github.com/blurt/team-server/internal/buildinfo.Commit=$(GIT_COMMIT) -X github.com/blurt/team-server/internal/buildinfo.BuildTime=$(BUILD_TIME)

build:
	go build -ldflags "$(LDFLAGS)" -o bin/blurt-server ./cmd/blurt-server

test:
	go test ./...

test-race:
	go test -race -v ./...

up:
	docker compose up -d postgres

down:
	docker compose down

clean:
	rm -rf bin
