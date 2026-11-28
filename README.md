# hachi

Self-hosted product analytics and crash reporting in one place.
Privacy: [PRIVACY.md](PRIVACY.md).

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

Two packages on pub.dev, always released together with one version number:
[`hachi_flutter`](https://pub.dev/packages/hachi_flutter) (analytics) and
the optional [`hachi_sentry`](https://pub.dev/packages/hachi_sentry) (puts
the hachi user and session on `sentry_flutter` events; it does not depend on
`hachi_flutter`).

```yaml
dependencies:
  hachi_flutter: ^0.2.0
  hachi_sentry: ^0.2.0      # optional
```

```dart
await Hachi.init(HachiOptions(
  endpoint: 'https://hachi.example.com',
  apiKey: 'YOUR_INGEST_KEY',
));

Hachi.track('export_done', {'duration_ms': 1200});
Hachi.identify('user-123');
Hachi.people.set({'plan': 'pro'});

// with hachi_sentry, after SentryFlutter.init:
await HachiSentry.install(
  userId: () => Hachi.distinctId,
  sessionId: () => Hachi.sessionId,
  changes: Hachi.identityChanges,
);
```

From git instead: `git: {url: https://github.com/xcc3641/hachi.git, path:
sdk/hachi_flutter, ref: sdk-v0.2.0}` (and `path: sdk/hachi_sentry`).

Full API, offline behaviour and limits: [sdk/hachi_flutter/README.md](sdk/hachi_flutter/README.md),
[sdk/hachi_sentry/README.md](sdk/hachi_sentry/README.md).

### Privacy

The SDK sends no automatic events. Each batch carries a device context
(platform, OS and version, app version and build, device model, locale, UTC
offset, SDK version, environment). It does not collect advertising ids,
vendor ids, location or contacts, and the anonymous id is a random UUID
stored by the app. The server does not store client IP addresses (the web
tracker only uses them, in memory, inside a visitor hash whose salt changes every month).
What hachi collects, how long it keeps it, and the code behind each point:
[PRIVACY.md](PRIVACY.md).

## Development

```sh
make dev-up && make ci       # build, vet, tests against the dev databases, leak guard
```

Rules for changes, the code map and the leak guard: [AGENTS.md](AGENTS.md).
Both SDK packages share one version and are released together: bump both,
publish both to pub.dev, tag `sdk-vX.Y.Z`. Tags are never moved.

## License

MIT, see [LICENSE](LICENSE). Third-party code and dependencies:
[NOTICE](NOTICE), [THIRD_PARTY.md](THIRD_PARTY.md).
