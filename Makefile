PROJECT_NAME := overleaf-sync
BINARY_NAME  := $(PROJECT_NAME)
SRC_DIR      := ./cmd
VERSION      := $(shell cat VERSION 2>/dev/null || echo dev)

DOCKER_REPO ?= ghcr.io/pfisterer/$(PROJECT_NAME)
DOCKER_TAG  ?= $(VERSION)

.DEFAULT_GOAL := build

.PHONY: build run test vet tidy docker-build publish clean help

build:
	@mkdir -p ./tmp/build
	@set -e; GOOS=$${BUILD_GOOS:-$$(go env GOOS)} GOARCH=$${BUILD_GOARCH:-$$(go env GOARCH)} go build -ldflags "-s -w -X main.version=$(VERSION)" -o ./tmp/build/$(BINARY_NAME) $(SRC_DIR)
	@echo "✅ Binary: ./tmp/build/$(BINARY_NAME)"

run: build
	@./tmp/build/$(BINARY_NAME)

vet:
	@go vet ./...

test:
	@go test ./...

tidy:
	go mod tidy

docker-build:
	docker build --progress=plain -t "$(DOCKER_REPO):$(DOCKER_TAG)" .

# Release from this machine (linux/amd64) instead of waiting for CI: refuses a dirty tree and a version that is already published, so what is in the registry is always exactly one commit. Needs `docker login ghcr.io` with a token that may write packages.
publish: vet test
	@test -z "$$(git status --porcelain)" || { echo "✗ uncommitted changes — commit first"; exit 1; }
	@if docker buildx imagetools inspect "$(DOCKER_REPO):$(VERSION)" >/dev/null 2>&1; then echo "✗ $(DOCKER_REPO):$(VERSION) is already published — bump VERSION first"; exit 1; fi
	docker buildx build --platform linux/amd64 --tag "$(DOCKER_REPO):$(VERSION)" --tag "$(DOCKER_REPO):latest" --push .

clean:
	rm -rf ./tmp/build

help:
	@echo "build | run | test | vet | tidy | docker-build | publish | clean"
