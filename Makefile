VERSION ?= dev
OUTPUT ?= dist/onecat

.PHONY: build test check

build:
	mkdir -p "$(dir $(OUTPUT))"
	go build -trimpath -ldflags "-X main.version=$(VERSION)" -o "$(OUTPUT)" ./cmd/onecat

test:
	go test ./...
	go test -race ./...
	go vet ./...

check: test
	test -z "$$(gofmt -l cmd internal test)"
