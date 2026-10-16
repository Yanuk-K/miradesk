GO ?= go

.PHONY: build run test live lint docker

build:
	$(GO) build -trimpath -ldflags "-s -w" -o bin/miradesk ./cmd/miradesk

run: build
	./bin/miradesk serve

test:
	$(GO) test ./...

# Smoke tests against the real public APIs (network required)
live:
	$(GO) test -tags live ./internal/ -v -count=1

lint:
	$(GO) vet ./...

docker:
	docker build -t miradesk .
