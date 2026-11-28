# hachi_flutter

Product analytics for Flutter apps, sent to a self-hosted hachi server.
No native code of its own; depends on `path_provider`, `package_info_plus`
and `device_info_plus`. iOS and Android. On the web it compiles and runs
memory-only (nothing persisted, nothing sent; not verified yet).

## Install

```yaml
dependencies:
  hachi_flutter: ^0.2.0
```

Or straight from git:

```yaml
dependencies:
  hachi_flutter:
    git:
      url: https://github.com/xcc3641/hachi.git
      path: sdk/hachi_flutter
      ref: sdk-v0.2.0
```

`hachi_flutter` and the optional [`hachi_sentry`](https://pub.dev/packages/hachi_sentry)
always share one version number and are released together.

## Initialise

```dart
await Hachi.init(HachiOptions(
  endpoint: 'https://hachi.example.com',
  apiKey: 'YOUR_INGEST_KEY',
  environment: 'production',
));
```

`init` reads the stored identity, opens the offline queue and the device
context, then sends whatever an earlier run left behind. Calling it again
returns the same Future; a second call with another endpoint or key is
ignored and reported to `onError`. It never fails: if the storage directory
cannot be used the SDK runs memory-only.

Calls made **before** `init` finishes are not lost: they are kept in call
order (up to 100 events / profile updates, oldest dropped and counted) and
applied once the state is loaded. `identify`, super properties and opt-out
calls in that window take effect in the same order.

| Option | Default | |
|---|---|---|
| `endpoint`, `apiKey` | required | |
| `environment` | `production` | sent as `ctx.env` |
| `flushAt` / `flushInterval` | 50 records / 10 s | a batch is sent when either is reached |
| `maxQueueBytes` | 5 MB | over it the oldest batches are deleted (counted) |
| `connectTimeout` / `requestTimeout` | 10 s / 30 s | |
| `sessionTimeout` | 30 min | |
| `optOutByDefault` | false | |
| `clearQueueOnOptOut` | true | |
| `debug` | false | prints swallowed errors and send outcomes |
| `onError` | — | every swallowed error |

The remaining fields (`storageDirectory`, `now`, `timer`, `random`,
`httpClient`, `deviceInfo`, `locale`) are for tests.

## API

Everything except `init`, `flush`, `optOut` and `optIn` returns
synchronously. Nothing throws.

### `Hachi.track(name, [properties])`

```dart
Hachi.track('export_done', {'duration_ms': 1200, 'preset': 'tiktok'});
```

| Value | Sent as |
|---|---|
| String, int, double, bool | as is |
| DateTime | ISO-8601 UTC string |
| List (any Iterable), Map | same JSON structure, converted recursively |
| `null` | key dropped |
| NaN, ±Infinity | key dropped, counted |
| anything else | `toString()`, counted |

Limits (the server's): name ≤ 128 characters, ≤ 255 properties, ≤ 32 KB of
properties. Over a limit the record is **truncated, not dropped**: the name
is cut, the first 255 properties are kept, and for size the last
properties are dropped until it fits. Counted as `truncated`.

`id` and `ts` are fixed at the call; super properties are merged in at the
call (the event's own keys win; later changes do not touch queued events).

### Super properties

```dart
Hachi.registerSuperProperties({'vip_active': true});         // overwrite
Hachi.registerSuperPropertiesOnce({'first_app_version': '1.5.2'}); // keep existing
Hachi.unregisterSuperProperty('vip_active');
Hachi.superProperties; // copy
```

Persisted; the first event of a cold start already carries them.

### `Hachi.identify(id)` / `Hachi.reset()`

`identify(id)`: later records use `id`; one `identify` record links the
anonymous id to it (the server merges them, one hop). Identifying with the
current id again — e.g. on every cold start — does nothing, also across
restarts.

`reset({keepSuperProperties = false})`: new anonymous id and new session;
nothing is queued. Works while opted out.

### People

```dart
Hachi.people.set({'locale': 'ja'});
Hachi.people.setOnce({'first_seen_at': DateTime.now()});
Hachi.people.unset(['notif_channel']);
```

Applies to the current distinct id (the anonymous id before `identify`).
`setOnce` is guaranteed by the server; nothing is stored locally. Same value
rules and limits as `track`.

### Opt-out

```dart
await Hachi.optOut();   // persisted; stops collecting and sending; clears the queue
await Hachi.optIn();    // persisted; resumes
Hachi.isOptedOut;
```

Calls made while opted out are dropped and not counted. Identity and super
properties are kept. With `clearQueueOnOptOut: false` the queue is kept,
unsent, until `optIn`.

### `Hachi.flush()`

Seals the current batch and sends everything queued. The Future completes
when this attempt is over, whether it succeeded or not; it never fails.
Batches are also sent automatically (50 records / 10 s / app to the
background / back to the foreground), so call it only on critical paths.

### Identity

```dart
Hachi.distinctId;  Hachi.anonymousId;  Hachi.sessionId;  Hachi.identity;
Hachi.identityChanges.listen(...);   // after init, identify, reset, new session
Hachi.trackedEvents.listen(...);     // every queued track, as sent
```

All ids are empty until `init` finished. A session ends after 30 minutes
without `track` and without returning to the foreground.

## Offline behaviour

Records are appended to segment files under
`<application support>/hachi/<key hash>/`, one batch per file, and sent
oldest first, one request at a time. Network errors, timeouts, 429, 5xx
and 401/403/404 that do not come from the hachi origin are retried with
back-off (5 s doubling to 10 min, `Retry-After` honoured); nothing is
dropped for them. Data is only lost when it is older than 14 days or the
queue is over 5 MB; both are counted and reported to the server in an
`sdk_stats` record. No automatic events are sent.

## Privacy

Each batch carries a device context: platform, OS and version, app version
and build, device model, locale, UTC offset, SDK version, environment.
**Not collected:** advertising ids, IP address (the server does not store
it), location.

## Migrating from Mixpanel

| Mixpanel (`mixpanel_flutter`) | hachi |
|---|---|
| `Mixpanel.init(token, trackAutomaticEvents: false)` | `Hachi.init(HachiOptions(endpoint:, apiKey:))` (never automatic events) |
| `mixpanel.track(name, properties: p)` | `Hachi.track(name, p)` |
| `registerSuperProperties` / `registerSuperPropertiesOnce` / `unregisterSuperProperty` | same names |
| `identify(id)` | `Hachi.identify(id)` |
| `reset()` | `Hachi.reset()` |
| `getPeople().set(k, v)` / `setOnce(k, v)` / `unset(k)` | `Hachi.people.set({k: v})` / `setOnce({k: v})` / `unset([k])` |
| `optOutTracking()` / `optInTracking()` / `hasOptedOutTracking()` | `Hachi.optOut()` / `optIn()` / `isOptedOut` (sync getter) |
| `flush()` | `Hachi.flush()` |
| `getDistinctId()` | `Hachi.distinctId` (sync) |
| `setUseIpAddressForGeolocation(false)` | not needed |
| `setServerURL` | `HachiOptions.endpoint` |

Differences worth knowing:

* Null values are dropped by the SDK — no need to clean them first.
* `optOut` keeps identity and super properties (Mixpanel clears them).
* People updates before `identify` go to the anonymous id and stay there
  (Mixpanel holds them until `identify`).
* Device fields (`os`, `app_version`, …) are columns of each event, not
  `$os`-style properties.
