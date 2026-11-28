# hachi

Self-hosted product analytics and crash reporting in one place.

| Part | Where | What |
|---|---|---|
| Server | `cmd/hachi`, `internal/`, `pkg/` | One Go binary on Postgres + ClickHouse. Takes analytics batches from the Flutter SDK, Sentry envelopes from the stock Sentry SDKs, and an Umami-compatible web tracker. Grouping, symbolication (Dart, native, ProGuard), alerts, queries, CLI. |
| Flutter SDK | `sdk/hachi_flutter` | `track`, super properties, `identify`, people, opt-out, offline queue. |
| Sentry bridge | `sdk/hachi_sentry` | Optional, independent package: puts the hachi user and session on Sentry events. |
| macOS console | `console/` | Native desktop app (MyGo) for dashboards, issues and settings. |

Docs (Chinese): [architecture](docs/architecture.md),
[wire protocol](docs/wire.md), [Flutter SDK design](docs/flutter-sdk.md),
[CLI](docs/cli.md). Where code and docs live, and the rules for changes:
[AGENTS.md](AGENTS.md).

## Quick start

Needs Go (see `go.mod`) and Docker.

```sh
make dev-up                  # Postgres + ClickHouse on 127.0.0.1 (docker compose)
make build                   # bin/hachi
./bin/hachi migrate
./bin/hachi serve            # 127.0.0.1:18100

# in another shell: a project with an analytics key and a Sentry DSN
./bin/hachi admin project create --slug demo --prefix DEMO --host 127.0.0.1:18100
```

Or run the server in a container too: `make image && make dev-app-up`
(listens on 127.0.0.1:18190). `make dev-down` stops the stack and keeps the
volumes. `make ci` builds, vets and runs the tests against the dev databases.

Configuration is environment variables: `HACHI_ADDR`, `HACHI_DATA_DIR`,
`HACHI_PG_DSN`, `HACHI_CH_DSN`, `HACHI_ENV`, `HACHI_PUBLIC_HOST`
(see `internal/config`). The dev defaults match `deploy/dev/.env.example`;
put the server behind a TLS reverse proxy before exposing it.

## Flutter SDK

Not on pub.dev; depend on it from git:

```yaml
dependencies:
  hachi_flutter:
    git:
      url: https://github.com/xcc3641/hachi.git
      path: sdk/hachi_flutter
      ref: hachi_flutter-v0.1.0
```

```dart
await Hachi.init(HachiOptions(
  endpoint: 'https://hachi.example.com',
  apiKey: 'YOUR_INGEST_KEY',
));

Hachi.track('export_done', {'duration_ms': 1200});
Hachi.identify('user-123');
Hachi.people.set({'plan': 'pro'});
```

Full API, offline behaviour and limits: [sdk/hachi_flutter/README.md](sdk/hachi_flutter/README.md).

### Sentry bridge (optional)

A separate package with its own version and tag; it does not depend on
`hachi_flutter`, so both can be pinned to their own tags:

```yaml
dependencies:
  hachi_sentry:
    git:
      url: https://github.com/xcc3641/hachi.git
      path: sdk/hachi_sentry
      ref: hachi_sentry-v0.2.0
```

```dart
await HachiSentry.install(
  userId: () => Hachi.distinctId,
  sessionId: () => Hachi.sessionId,
  changes: Hachi.identityChanges,
);
```

Details: [sdk/hachi_sentry/README.md](sdk/hachi_sentry/README.md).

### Privacy

The SDK sends no automatic events. Each batch carries a device context
(platform, OS and version, app version and build, device model, locale, UTC
offset, SDK version, environment). It does not collect advertising ids,
vendor ids, location or contacts, and the anonymous id is a random UUID
stored by the app. The server does not store client IP addresses (the web
tracker only uses them, in memory, inside a visitor hash whose salt changes every month).

## Development

```sh
make dev-up && make ci       # build, vet, tests against the dev databases, leak guard
```

Rules for changes, the code map and the leak guard: [AGENTS.md](AGENTS.md).
SDK releases are tagged `hachi_flutter-vX.Y.Z` and `hachi_sentry-vX.Y.Z`; tags are never moved.

## License

MIT, see [LICENSE](LICENSE). Third-party code and dependencies:
[NOTICE](NOTICE), [THIRD_PARTY.md](THIRD_PARTY.md).
