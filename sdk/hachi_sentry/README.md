# hachi_sentry

Optional bridge for `sentry_flutter` (9.8 – 10.x): Sentry events carry the
hachi user and session, so hachi can show a user's events before a crash
and compute crash-free users per version.

It does **not** depend on `hachi_flutter`; the app passes the ids in, so the
two packages are versioned and pinned separately.

## Do you need it?

Only if the app does not already give both SDKs the same user id. If the app
already sets Sentry `user.id` to the id it identifies with in hachi, events
link without this package; what the bridge adds on top is the session tag.

## Install

```yaml
dependencies:
  hachi_sentry:            # not on pub.dev
    git:
      url: https://github.com/xcc3641/hachi.git
      path: sdk/hachi_sentry
      ref: hachi_sentry-v0.2.0
```

## Use

Global scope, kept up to date on identify / reset / new session:

```dart
await SentryFlutter.init((o) => o.dsn = '…');
await Hachi.init(HachiOptions(endpoint: '…', apiKey: 'YOUR_INGEST_KEY'));
await HachiSentry.install(
  userId: () => Hachi.distinctId,
  sessionId: () => Hachi.sessionId,
  changes: Hachi.identityChanges,
);

// optional: every tracked event as a Sentry breadcrumb
Hachi.trackedEvents.listen(
    (e) => HachiSentry.breadcrumb(e.name, e.properties, e.timestampMs));
```

`install` sets `user.id` to `userId()` (other user fields kept) and the tag
`hachi.session_id` to `sessionId()`, and applies both again whenever
`changes` fires.

Or per event, without global state:

```dart
await SentryFlutter.init((o) {
  o.dsn = '…';
  o.addEventProcessor(HachiSentryEventProcessor(
    userId: () => Hachi.distinctId,
    sessionId: () => Hachi.sessionId,
  ));
});
```

The processor fills `user.id` only when the event has none (an id the app
set itself wins) and adds `hachi.session_id` unless already tagged. Empty ids
(before `Hachi.init`) leave events unchanged.

No native code. MIT.
