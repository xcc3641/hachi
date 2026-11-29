# AGENTS.md

Guide for coding agents (and humans) working on hachi. `CLAUDE.md` points
here.

## Three rules

1. **Real data and internal docs live only in `../hachi-private`.** Test data
   recorded from real devices or production goes in
   `../hachi-private/overlay/<package>/testdata/realdata/`, with its tests in
   `*_realdata_test.go` (first line `//go:build realdata`), also under
   `overlay/`. Deployment, operations and design notes live in
   `../hachi-private/docs/`. Tests in this repo use obviously fake values
   (`demo`, `com.example.app@1.0.0+1`, `hachi.example.com`).
2. **Never bypass the leak guard.** `scripts/guard.sh` runs in `make ci` and
   in the pre-commit / pre-push hooks (set up by `make private-link`). It
   fails on private identifiers, secrets, tracked `realdata/` or `docs/notes/`
   paths, binary fixtures outside `scripts/guard/fixture-dirs.txt`, and
   commit e-mails that are not allowed. Fix what it reports; no
   `--no-verify`.
3. **Never move a release tag or force-push.** `hachi_flutter` and
   `hachi_sentry` share one version: any change to either bumps both to the
   same new version (`pubspec.yaml`, `CHANGELOG.md`, and `sdkVersion` in
   `sdk/hachi_flutter/lib/src/version.dart`), both are published to pub.dev,
   and the commit is tagged `sdk-vX.Y.Z`. `hachi_sentry` does not depend on
   `hachi_flutter`. A fix gets a new version, never a moved tag.

## Setup

```sh
make private-link   # link ../hachi-private/overlay in, set the git hooks (needs ../hachi-private)
make dev-up         # Postgres + ClickHouse on 127.0.0.1 (deploy/dev)
make ci             # build, vet, tests against the dev databases, leak guard
```

`../hachi-private` is the private companion repo next to the main checkout;
every git worktree of this repo finds the same one (`scripts/private-dir.sh`).
Without it `make ci` still runs everything except the real-data tests and the
content part of the guard.

## Where things are

| Task | Read | Code |
|---|---|---|
| Overall design, storage, privacy defaults | `docs/architecture.md` | |
| HTTP API, wire formats (contract: add, never change) | `docs/wire.md` | `pkg/api/` |
| CLI (`hachi login`, `query`, `issues`, `admin …`) | `docs/cli.md` | `cmd/hachi/` (one file per command, registered in `init()`) |
| Flutter SDK | `docs/flutter-sdk.md`, `sdk/hachi_flutter/README.md` | `sdk/hachi_flutter/`, `sdk/hachi_sentry/` |
| Analytics ingest (`/v1/batch`) | `docs/wire.md` | `internal/ingest/analytics/`, `internal/pipeline/events/`, `internal/pipeline/people/` |
| Crash ingest (Sentry envelopes), grouping, symbolication | `docs/wire.md` | `internal/ingest/sentry/`, `internal/pipeline/crash/`, `internal/grouping/`, `internal/symbolicate/`, `internal/debugfiles/`, `third_party/dartsym/` |
| Web analytics (Umami-compatible tracker) | `docs/wire.md` | `internal/ingest/web/`, `internal/query/web.go` |
| Queries (trends, funnels, retention, people) | `docs/wire.md` | `internal/query/`, `internal/store/ch/` |
| Issues API, alerts, sentry-cli upload | `docs/wire.md` | `internal/crashapi/`, `internal/alert/`, `internal/sentrycli/` |
| Auth, keys, tokens, pairing | `docs/wire.md` | `internal/auth/`, `internal/httpd/`, `internal/admin/` |
| Schema and migrations (never edit an applied one; add a file) | | `internal/store/pg/migrations/`, `internal/store/ch/migrations/` |
| Disk queue, background jobs, export, retention | | `internal/spool/`, `internal/jobs/` |
| Importers (Mixpanel, Umami, crashlite) | | `internal/importer/` |
| Move a project's events between instances (`admin export bundle` / `admin import bundle`) | `docs/bundle.md` | `internal/bundle/` |
| Wiring modules into `hachi serve` | | `internal/app/` |
| macOS console | | `console/` (own `go.mod`, `make -C console …`) |
| Module design notes (one per package: spool, query, grouping, …) | `../hachi-private/docs/notes/<module>.md` | |
| Detailed agent rules, decisions (`D1`, `D2`, … in comments), plans | `../hachi-private/docs/notes/agent-rules.md` and the other files in `../hachi-private/docs/` | |
| Deployment and operations | `../hachi-private/docs/` and `../hachi-private/README.md` | deploy targets: `../hachi-private/private.mk` |

## Working rules

- Commits: one-line subject, `type(scope): subject`, imperative, ≤ 72
  characters. Add only your own paths (`git add <path>`), never
  `git add -A` in a shared checkout.
- `pkg/api/`, `docs/wire.md` and applied migrations are contracts: add,
  don't change. Need a change? Stop and report it.
- New dependency: `go get pkg@version` and commit `go.mod` / `go.sum` with
  your change.
- Integration tests create their own temporary databases through
  `internal/testutil`; never write test data into the default dev databases.
- Tests cover logic, algorithms, data conversion and edge cases. No UI,
  widget or snapshot tests.
- Before you report done: `make ci` green (with `../hachi-private` present),
  and for Dart changes `flutter analyze` + `flutter test` in the package.
  Report what you ran and what you could not verify.
