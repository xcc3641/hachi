# hachi_sentry

Optional bridge between `hachi_flutter` and `sentry_flutter` (9.8 – 10.x):
Sentry events carry the hachi user and session, so hachi can show a user's
events before a crash and compute crash-free users per version.

## Do you need it?

Only if the app does not already give both SDKs the same user id.
ClipApp does (`crash_reporting.dart` sets Sentry `user.id` to the install
id, and analytics identifies with the same install id), so it links
without this package. What the bridge adds on top is the session tag.

## Use

Global scope, kept up to date on identify / reset / new session:

```dart
await SentryFlutter.init((o) => o.dsn = '…');
await Hachi.init(HachiOptions(endpoint: '…', apiKey: 'hk_pub_…'));
await HachiSentry.install();                    // breadcrumbs: false
// await HachiSentry.install(breadcrumbs: true); // also every track as a breadcrumb
```

`install` sets `user.id` = `Hachi.distinctId` (other user fields kept) and
the tag `hachi.session_id`.

Or per event, without global state:

```dart
await SentryFlutter.init((o) {
  o.dsn = '…';
  o.addEventProcessor(HachiSentryEventProcessor());
});
```

The processor fills `user.id` only when the event has none (an id the app
set itself wins) and adds `hachi.session_id` unless already tagged. Before
`Hachi.init` the ids are empty and events pass unchanged.

No native code. MIT.
