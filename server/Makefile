.PHONY: build test test-race up down clean

build:
	go build -o bin/blurt-server ./cmd/blurt-server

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
