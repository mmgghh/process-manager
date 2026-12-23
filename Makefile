GO ?= go
VERSION ?= dev
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
MODULE := github.com/mmgghh/process-manager
BINARY := dist/process-manager
HELPER_BINARY := dist/process-manager-helper
LDFLAGS := -s -w -X $(MODULE)/internal/buildinfo.Version=$(VERSION) -X $(MODULE)/internal/buildinfo.Commit=$(COMMIT)

.PHONY: build test race lint vendor package package-user clean docs licenses notices

build:
	@mkdir -p dist
	CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/process-manager
	CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o $(HELPER_BINARY) ./cmd/process-manager-helper

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

lint:
	@unformatted="$$(gofmt -l .)"; if [ -n "$$unformatted" ]; then echo "gofmt needed:"; echo "$$unformatted"; exit 1; fi
	$(GO) vet ./...

vendor:
	$(GO) mod vendor

docs:
	bash scripts/tests/docs_test.sh

licenses:
	bash scripts/licenses.sh --check

notices:
	bash scripts/licenses.sh --write

package: build
	@echo "release packaging is implemented in a later phase"

package-user:
	VERSION="$(VERSION)" SOURCE_DATE_EPOCH="$(SOURCE_DATE_EPOCH)" bash scripts/package-user.sh

clean:
	rm -rf dist
