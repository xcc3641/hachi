
SHA := $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)
ifneq ($(shell git status --porcelain --untracked-files=no 2>/dev/null),)
SHA := $(SHA)-dirty
endif
LDFLAGS := -s -w -X main.gitSHA=$(SHA)
GOBUILD := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"

COMPOSE := docker compose -f deploy/dev/docker-compose.yml
DEV_ENV := deploy/dev/.env
IMAGE   := hachi

# The private companion directory (scripts/private-dir.sh): real-data tests,
# internal notes and deploy files, linked in by scripts/private-link.sh, and
# private.mk with the deploy targets. Without it everything here still builds
# and tests; with it `make ci` also runs the real-data tests and the full
# leak guard.
PRIVATE := $(shell scripts/private-dir.sh 2>/dev/null)
GOTAGS  := $(if $(PRIVATE),-tags realdata)

.PHONY: build build-linux test vet ci dev-env dev-up dev-down image dev-app-up links private-link guard


build:
	$(GOBUILD) -o bin/hachi ./cmd/hachi

build-linux:
	GOOS=linux GOARCH=arm64 $(GOBUILD) -o build/linux-arm64/hachi ./cmd/hachi

test: links
	go test $(GOTAGS) ./...

vet: links
	go vet $(GOTAGS) ./...

ci: links build vet guard
	HACHI_TEST_REQUIRE_DB=1 go test $(GOTAGS) -count=1 ./...

links:
ifneq ($(PRIVATE),)
	scripts/private-link.sh
endif

private-link:
	scripts/private-link.sh

# Leak guard (scripts/guard.sh): layout rules always; content (private word
# list and identifiers, gitleaks) when the private directory is there.
guard:
	scripts/guard.sh $(if $(PRIVATE),tracked,structure)

$(DEV_ENV):
	cp deploy/dev/.env.example $(DEV_ENV)

dev-env: $(DEV_ENV)

dev-up: $(DEV_ENV)
	$(COMPOSE) up -d --wait postgres clickhouse

# Keeps volumes. Removing them is a manual, deliberate `docker volume rm`.
dev-down:
	$(COMPOSE) --profile app down

image: build-linux
	docker build -f deploy/Dockerfile -t $(IMAGE):$(SHA)-dev -t $(IMAGE):dev build/linux-arm64

dev-app-up: dev-up
	$(COMPOSE) --profile app up -d --wait hachi


-include $(wildcard $(PRIVATE)/private.mk)
