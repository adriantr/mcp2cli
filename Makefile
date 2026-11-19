BINARY            := mcp2cli
PREFIX            ?= $(HOME)/.local
VERSION           ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
CODESIGN_IDENTITY ?= mcp2cli local signing
CODESIGN_ID       := io.github.adriantr.mcp2cli
GOLANGCI_VERSION  := v2.15.0
GOVULN_VERSION    := v1.10.0
GITLEAKS_VERSION  := v8.30.1
# `go run pkg@version` ignores go.mod's toolchain; pin it to the module's.
GORUN             := GOTOOLCHAIN=$(shell go env GOVERSION) go run

.PHONY: build install sign signing-cert test lint vuln secrets check clean

build:
	go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(BINARY) ./cmd/mcp2cli
	@$(MAKE) --no-print-directory sign FILE=$(BINARY)

install: build
	install -d $(PREFIX)/bin
	install -m 0755 $(BINARY) $(PREFIX)/bin/$(BINARY)
	@$(MAKE) --no-print-directory sign FILE=$(PREFIX)/bin/$(BINARY)
	@echo "installed $(PREFIX)/bin/$(BINARY) ($(VERSION))"

# On macOS, sign with a stable identity so Keychain "Always Allow" survives
# rebuilds. See scripts/macos-signing-cert.sh. No-op elsewhere.
sign:
ifeq ($(shell uname -s),Darwin)
	@if security find-identity -v -p codesigning 2>/dev/null | grep -qF '"$(CODESIGN_IDENTITY)"'; then \
		codesign --force --sign "$(CODESIGN_IDENTITY)" --identifier $(CODESIGN_ID) $(FILE) && \
		echo "signed $(FILE) as \"$(CODESIGN_IDENTITY)\""; \
	else \
		echo "note: no \"$(CODESIGN_IDENTITY)\" signing identity; Keychain will prompt after each rebuild." >&2; \
		echo "      run 'make signing-cert' once to fix that." >&2; \
	fi
endif

signing-cert:
	./scripts/macos-signing-cert.sh

test:
	go test -race -count=1 ./...

lint:
	$(GORUN) github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION) run

vuln:
	$(GORUN) golang.org/x/vuln/cmd/govulncheck@$(GOVULN_VERSION) ./...

secrets:
	$(GORUN) github.com/zricethezav/gitleaks/v8@$(GITLEAKS_VERSION) git --redact --verbose .

check: test lint vuln secrets

clean:
	rm -f $(BINARY) coverage.out
