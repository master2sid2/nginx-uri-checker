VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/master2sid2/nginx-uri-checker/internal/version.Version=$(VERSION)
IMAGE   ?= ghcr.io/master2sid2/nginx-uri-checker
export GOFLAGS := -p=2

.PHONY: build run dev test race vet fmt lint docker

build: ## static binary in ./bin
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/nginx-uri-checker ./cmd/nginx-uri-checker

run: build
	./bin/nginx-uri-checker serve

dev: ## serve the UI from disk: UI edits need no rebuild
	go run ./cmd/nginx-uri-checker serve -static-dir web/static -log-level debug

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -l -w .

lint:
	golangci-lint run ./...

docker:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) -t $(IMAGE):latest .
