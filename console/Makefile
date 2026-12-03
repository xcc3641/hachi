# hachi console.

APP_DIR := cmd/hachi-console
SHOTS   ?= build/shots

SHA := $(shell git rev-parse --short=7 HEAD 2>/dev/null || echo "")
ifneq ($(shell git status --porcelain --untracked-files=no 2>/dev/null),)
SHA := $(SHA)-dirty
endif
BUILD_TIME := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
APP_VERSION := $(shell sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' $(APP_DIR)/mygo.json)
BUILDINFO_PKG := github.com/xcc3641/hachi/console/internal/buildinfo
VERSION_LDFLAGS := $(if $(SHA),-X $(BUILDINFO_PKG).Commit=$(SHA)) -X $(BUILDINFO_PKG).BuildTime=$(BUILD_TIME)
TEST_LDFLAGS := $(if $(APP_VERSION),-X $(BUILDINFO_PKG).Version=$(APP_VERSION)) $(VERSION_LDFLAGS)

.PHONY: build check smoke shots run e2e

# The Mac app, ad hoc signed: build/darwin-arm64/Hachi Console.app (+ dmg).
build:
	MYGO_LDFLAGS="$(strip $(MYGO_LDFLAGS) $(VERSION_LDFLAGS))" go tool mygo build $(APP_DIR)

# Compile and vet every package.
check:
	go build ./... && go vet ./...

# Headless smoke checks and the unit tests (no window).
smoke:
	go test ./...

# Headless frames of a few states, for a human to look at.
shots:
	mkdir -p $(SHOTS)
	HACHI_CONSOLE_SHOTS=$(abspath $(SHOTS)) go test -ldflags "$(strip $(TEST_LDFLAGS))" ./internal/app -run 'TestPagesBuild|TestPairForm|TestRevokedAndDisconnect' -count=1

# The app from source, rebuilt and restarted on every save (mygo dev).
run:
	go tool mygo dev $(APP_DIR)

# An app that mygo-automation can drive (MYGO_AUTOMATION=<socket>), in
# build/e2e, and the automation CLI of the locked mygo version.
e2e:
	MYGO_LDFLAGS="$(strip $(MYGO_LDFLAGS) $(VERSION_LDFLAGS))" GOFLAGS=-tags=e2e go tool mygo build -debug -skip-dmg -o ../../build/e2e $(APP_DIR)
	go build -o build/mygo-automation github.com/egoist/mygo/plugins/automation/cmd/mygo-automation
