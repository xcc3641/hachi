## 0.2.0

* First release on pub.dev. Released together with `hachi_sentry` 0.2.0:
  both packages share one version number from now on.
* No API changes.

## 0.1.0

* Public API: `Hachi.init`, `track`, super properties, `identify` / `reset`,
  `people.set` / `setOnce` / `unset`, `optOut` / `optIn`, `flush`,
  `distinctId` / `sessionId`, `identityChanges` / `trackedEvents`.
* Calls before `init` are kept in order (up to 100 records).
* Property cleaning and server limits (truncate, never reject).
* 30-minute sessions; persisted anonymous id, identity, super properties
  and opt-out.
* Offline queue (append-only segment files) and sender with the retry
  classification of `docs/flutter-sdk.md` section 5.
* Pure-Dart `HachiCore` (`package:hachi_flutter/hachi_core.dart`) with all
  I/O injected.
