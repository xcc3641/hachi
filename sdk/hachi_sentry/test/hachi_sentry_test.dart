import 'dart:io';

import 'package:hachi_flutter/hachi_core.dart';
import 'package:hachi_sentry/hachi_sentry.dart';
import 'package:sentry_flutter/sentry_flutter.dart';
import 'package:test/test.dart';

void main() {
  late Directory dir;
  late HachiCore core;

  setUp(() async {
    dir = await Directory.systemTemp.createTemp('hachi_sentry_test_');
    core = HachiCore();
    await core.init(HachiOptions(
      endpoint: 'http://127.0.0.1:1',
      apiKey: 'hk_pub_0123456789abcdef0123456789abcdef',
      storageDirectory: dir.path,
    ));
  });
  tearDown(() async {
    await core.close();
    await dir.delete(recursive: true);
  });

  HachiSentryEventProcessor processor() => HachiSentryEventProcessor(
      distinctId: () => core.distinctId, sessionId: () => core.sessionId);

  group('HachiSentryEventProcessor', () {
    test('adds user.id and the session tag, following identify', () {
      final p = processor();
      var e = p.apply(SentryEvent(), Hint())!;
      expect(e.user!.id, core.distinctId);
      expect(core.distinctId, core.anonymousId);
      expect(e.tags![hachiSessionTag], core.sessionId);

      core.identify('install-1');
      e = p.apply(SentryEvent(tags: {'other': 'x'}), Hint())!;
      expect(e.user!.id, 'install-1');
      expect(e.tags, {'other': 'x', hachiSessionTag: core.sessionId});
    });

    test('keeps a user.id the app set, fills an empty one', () {
      final p = processor();
      final own = p.apply(
          SentryEvent(user: SentryUser(id: 'own', username: 'u')), Hint())!;
      expect(own.user!.id, 'own');
      expect(own.user!.username, 'u');
      final noId =
          p.apply(SentryEvent(user: SentryUser(email: 'a@b.c')), Hint())!;
      expect(noId.user!.id, core.distinctId);
      expect(noId.user!.email, 'a@b.c');
    });

    test('keeps an existing session tag', () {
      final e = processor()
          .apply(SentryEvent(tags: {hachiSessionTag: 'set'}), Hint())!;
      expect(e.tags![hachiSessionTag], 'set');
    });

    test('before Hachi.init (empty ids) the event is untouched', () {
      final e = HachiSentryEventProcessor().apply(SentryEvent(), Hint())!;
      expect(e.user, isNull);
      expect(e.tags, isNull);
    });
  });

  group('applyHachiIdentity', () {
    test('sets user.id and the tag on a scope, keeping other user fields',
        () async {
      final scope = Scope(SentryOptions());
      await scope.setUser(SentryUser(email: 'a@b.c'));
      await applyHachiIdentity(scope, core.identity);
      expect(scope.user!.id, core.distinctId);
      expect(scope.user!.email, 'a@b.c');
      expect(scope.tags[hachiSessionTag], core.sessionId);
      core.reset();
      await applyHachiIdentity(scope, core.identity);
      expect(scope.user!.id, core.anonymousId);
      expect(scope.tags[hachiSessionTag], core.sessionId);
    });
  });

  test('trackBreadcrumb', () {
    final b = trackBreadcrumb(const HachiTrackedEvent(
      name: 'export_done',
      properties: {'duration_ms': 1200},
      timestampMs: 1795748400000,
      distinctId: 'd',
      sessionId: 's',
    ));
    expect(b.category, 'hachi.track');
    expect(b.message, 'export_done');
    expect(b.data, {'duration_ms': 1200});
    expect(b.timestamp.millisecondsSinceEpoch, 1795748400000);
  });
}
