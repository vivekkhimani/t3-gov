BINARY := gov
MODULE := github.com/vivekkhimani/t3-gov
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "none")
BUILD_DATE ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.buildDate=$(BUILD_DATE)
INSTALL_DIR ?= $(HOME)/.local/bin

.PHONY: build build-fleetd test test-race vet lint fmt install cross-build clean

build:
	@mkdir -p bin
	go build -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/gov

build-fleetd:
	@mkdir -p bin
	go build -ldflags "$(LDFLAGS)" -o bin/fleetd ./cmd/fleetd

test:
	go test ./...

test-race:
	go test -race -count=1 ./...

vet:
	go vet ./...

lint:
	golangci-lint run ./...

fmt:
	golangci-lint fmt ./...

install: build
	@mkdir -p "$(INSTALL_DIR)"
	cp bin/$(BINARY) "$(INSTALL_DIR)/.$(BINARY).tmp"
	chmod 0755 "$(INSTALL_DIR)/.$(BINARY).tmp"
	mv -f "$(INSTALL_DIR)/.$(BINARY).tmp" "$(INSTALL_DIR)/$(BINARY)"
	@echo "Installed $(BINARY) to $(INSTALL_DIR)/$(BINARY)"

cross-build:
	@mkdir -p bin/dist
	GOOS=darwin GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o bin/dist/$(BINARY)-darwin-arm64 ./cmd/gov
	GOOS=darwin GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o bin/dist/$(BINARY)-darwin-amd64 ./cmd/gov
	GOOS=linux  GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o bin/dist/$(BINARY)-linux-arm64 ./cmd/gov
	GOOS=linux  GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o bin/dist/$(BINARY)-linux-amd64 ./cmd/gov
	GOOS=darwin GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o bin/dist/fleetd-darwin-arm64 ./cmd/fleetd
	GOOS=darwin GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o bin/dist/fleetd-darwin-amd64 ./cmd/fleetd
	GOOS=linux  GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o bin/dist/fleetd-linux-arm64 ./cmd/fleetd
	GOOS=linux  GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o bin/dist/fleetd-linux-amd64 ./cmd/fleetd

clean:
	rm -rf bin
