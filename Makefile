.PHONY: tui tui-build test-tui tui-release tui-release-signed build-web run test test-js test-e2e fmt tidy vet lint check desktop-dev desktop-build desktop-package desktop-release

build-web:
	npm run build:web

run: build-web
	go run ./cmd/server

# On macOS the terminal client links the C libsecp256k1 bundled with
# fiatjaf.com/nostr, which checks event signatures several times faster than the
# pure-Go fallback. That needs cgo and a C compiler (Xcode Command Line Tools),
# so other platforms build pure Go. TUI_PURE_GO=1 forces the fallback.
TUI_GO_ENV := CGO_ENABLED=0
TUI_GO_TAGS :=
ifeq ($(shell uname -s),Darwin)
ifndef TUI_PURE_GO
TUI_GO_ENV := CGO_ENABLED=1
TUI_GO_TAGS := -tags libsecp256k1
endif
endif

tui:
	$(TUI_GO_ENV) go run $(TUI_GO_TAGS) ./cmd/tui

tui-build:
	$(TUI_GO_ENV) go build -trimpath $(TUI_GO_TAGS) -o dist/ptxttr ./cmd/tui

test-tui:
	go test ./cmd/tui ./internal/apprun
ifneq ($(TUI_GO_TAGS),)
	$(TUI_GO_ENV) go test $(TUI_GO_TAGS) ./internal/nostrx
endif

tui-release: test-tui
	bash scripts/build-tui.sh

tui-release-signed: test-tui
	bash scripts/build-tui.sh --sign

test: build-web
	go test ./...
	$(MAKE) test-js

test-js:
	npm run test:unit

test-e2e: build-web
	@env -i HOME="$$HOME" PATH="$$PATH" USER="$$USER" LOGNAME="$$LOGNAME" \
		GOMODCACHE="$$HOME/go/pkg/mod" GOCACHE="$$HOME/Library/Caches/go-build" \
		go build -o /tmp/ptxt-e2e-server ./cmd/server
	npx playwright install chromium
	PTXT_E2E_SERVER=/tmp/ptxt-e2e-server npm run test:e2e

fmt:
	gofmt -w cmd internal

tidy:
	go mod tidy

vet: build-web
	go vet ./...

lint: build-web
	golangci-lint run ./...

check: fmt vet lint test

desktop-dev:
	npm run desktop:dev

desktop-build:
	npm run desktop:build

desktop-package:
	npm run desktop:package

desktop-release:
	@set -a; \
	if [ -f scripts/desktop/signing.env ]; then . scripts/desktop/signing.env; fi; \
	set +a; \
	APPLE_SIGNING_IDENTITY="$${APPLE_SIGNING_IDENTITY:-$${DEVELOPER_ID_APPLICATION:-}}" npm run desktop:release
