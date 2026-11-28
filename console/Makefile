# hachi console.

APP_DIR := cmd/hachi-console
SHOTS   ?= build/shots

.PHONY: build check smoke shots run e2e

# The Mac app, ad hoc signed: build/darwin-arm64/Hachi Console.app (+ dmg).
build:
	go tool mygo build $(APP_DIR)

# Compile and vet every package.
check:
	go build ./... && go vet ./...

# Headless smoke checks and the unit tests (no window).
smoke:
	go test ./...

# Headless frames of a few states, for a human to look at.
shots:
	mkdir -p $(SHOTS)
	HACHI_CONSOLE_SHOTS=$(abspath $(SHOTS)) go test ./internal/app -run 'TestPagesBuild|TestPairForm|TestRevokedAndDisconnect' -count=1

# The app from source, rebuilt and restarted on every save (mygo dev).
run:
	go tool mygo dev $(APP_DIR)

# An app that mygo-automation can drive (MYGO_AUTOMATION=<socket>), in
# build/e2e, and the automation CLI of the locked mygo version.
e2e:
	GOFLAGS=-tags=e2e go tool mygo build -debug -skip-dmg -o ../../build/e2e $(APP_DIR)
	go build -o build/mygo-automation github.com/egoist/mygo/plugins/automation/cmd/mygo-automation
