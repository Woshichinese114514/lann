GO ?= go
BIN := lann
DIST := dist
VERSION ?= 0.1.0-dev
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X lann/internal/version.Version=$(VERSION) -X lann/internal/version.Commit=$(COMMIT) -X lann/internal/version.Date=$(DATE)
export GOPROXY ?= https://goproxy.cn,direct

.PHONY: build test race integration cross dist dirs clean smoke

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/lann

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

integration:
	$(GO) test -tags integration ./test/ -count=1 -v

cross: dirs
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/linux-arm64/$(BIN) ./cmd/lann
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/linux-amd64/$(BIN) ./cmd/lann
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/windows-amd64/$(BIN).exe ./cmd/lann

dirs:
	mkdir -p $(DIST)/linux-arm64 $(DIST)/linux-amd64 $(DIST)/windows-amd64

dist: build cross

smoke: build
	./scripts/smoke.sh

clean:
	rm -rf $(DIST) $(BIN)
