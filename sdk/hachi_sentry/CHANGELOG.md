## 0.2.0

* No dependency on `hachi_flutter` any more: the app passes the ids in.
  `HachiSentry.install(userId:, sessionId:, changes:)` and
  `HachiSentryEventProcessor(userId:, sessionId:)` take getters (both
  required); `changes` is any stream that fires when they change, e.g.
  `Hachi.identityChanges`.
* `install(breadcrumbs: true)` is replaced by `HachiSentry.breadcrumb(name,
  properties, timestampMs)`, fed from `Hachi.trackedEvents`.
* `applyHachiIdentity(scope, identity)` → `applyHachiIds(scope, userId,
  sessionId)`; `trackBreadcrumb` takes name, properties and timestamp.
* First release on pub.dev, together with `hachi_flutter` 0.2.0: both
  packages share one version number from now on (git tag `sdk-vX.Y.Z`).

## 0.1.0

* `HachiSentry.install` / `HachiSentryEventProcessor` on top of
  `hachi_flutter` (path dependency).
