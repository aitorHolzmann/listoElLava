.PHONY: up down reset-db shell logs generate migrate-up migrate-down migrate-status lint vet test test-short check-gen build ci run

export HOST_UID := $(shell id -u)
export HOST_GID := $(shell id -g)
export DOCKER_GID := $(shell stat -c '%g' /var/run/docker.sock 2>/dev/null || echo 967)

COMPOSE := docker compose -f compose.yaml
EXEC := $(COMPOSE) exec app
DB_URL := $(or $(DATABASE_URL),postgres://lavadero:lavadero@db:5432/lavadero?sslmode=disable)

up:
	$(COMPOSE) up -d --build --wait

down:
	$(COMPOSE) down --remove-orphans

reset-db:
	$(COMPOSE) down -v --remove-orphans

shell: up
	$(EXEC) bash

logs:
	$(COMPOSE) logs -f

generate: up
	$(EXEC) go tool sqlc generate
	$(EXEC) go tool templ generate

migrate-up: up
	$(EXEC) go tool goose -dir migrations postgres "$(DB_URL)" up

migrate-down: up
	$(EXEC) go tool goose -dir migrations postgres "$(DB_URL)" down

migrate-status: up
	$(EXEC) go tool goose -dir migrations postgres "$(DB_URL)" status

lint: up
	$(EXEC) golangci-lint run ./...

vet: up
	$(EXEC) go vet ./...

test: up
	$(EXEC) go test -race -v ./...

test-short: up
	$(EXEC) go test -short -race -v ./...

check-gen: up
	$(EXEC) go tool sqlc generate
	$(EXEC) go tool templ generate
	git diff --exit-code

build: up
	$(EXEC) go build -o /tmp/listoellava ./cmd/listoellava

ci: check-gen lint vet test build

run: up migrate-up
	$(EXEC) go run ./cmd/listoellava
