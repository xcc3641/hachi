import 'package:hachi_sentry/hachi_sentry.dart';
import 'package:sentry_flutter/sentry_flutter.dart';
import 'package:test/test.dart';

void main() {
  var userId = '';
  var sessionId = '';
  setUp(() {
    userId = 'anon-1';
    sessionId = 'session-1';
  });

  HachiSentryEventProcessor processor() => HachiSentryEventProcessor(
      userId: () => userId, sessionId: () => sessionId);

  group('HachiSentryEventProcessor', () {
    test('adds user.id and the session tag, following the getters', () {
      final p = processor();
      var e = p.apply(SentryEvent(), Hint())!;
      expect(e.user!.id, 'anon-1');
      expect(e.tags![hachiSessionTag], 'session-1');

      userId = 'install-1';
      e = p.apply(SentryEvent(tags: {'other': 'x'}), Hint())!;
      expect(e.user!.id, 'install-1');
      expect(e.tags, {'other': 'x', hachiSessionTag: 'session-1'});
    });

    test('keeps a user.id the app set, fills an empty one', () {
      final p = processor();
      final own = p.apply(
          SentryEvent(user: SentryUser(id: 'own', username: 'u')), Hint())!;
      expect(own.user!.id, 'own');
      expect(own.user!.username, 'u');
      final noId =
          p.apply(SentryEvent(user: SentryUser(email: 'a@b.c')), Hint())!;
      expect(noId.user!.id, 'anon-1');
      expect(noId.user!.email, 'a@b.c');
    });

    test('keeps an existing session tag', () {
      final e = processor()
          .apply(SentryEvent(tags: {hachiSessionTag: 'set'}), Hint())!;
      expect(e.tags![hachiSessionTag], 'set');
    });

    test('empty ids (before Hachi.init) leave the event untouched', () {
      userId = sessionId = '';
      final e = processor().apply(SentryEvent(), Hint())!;
      expect(e.user, isNull);
      expect(e.tags, isNull);
    });
  });

  group('applyHachiIds', () {
    test('sets user.id and the tag on a scope, keeping other user fields',
        () async {
      final scope = Scope(SentryOptions());
      await scope.setUser(SentryUser(email: 'a@b.c'));
      await applyHachiIds(scope, 'anon-1', 'session-1');
      expect(scope.user!.id, 'anon-1');
      expect(scope.user!.email, 'a@b.c');
      expect(scope.tags[hachiSessionTag], 'session-1');
      await applyHachiIds(scope, 'anon-2', 'session-2');
      expect(scope.user!.id, 'anon-2');
      expect(scope.tags[hachiSessionTag], 'session-2');
    });

    test('an empty user id changes nothing', () async {
      final scope = Scope(SentryOptions());
      await applyHachiIds(scope, '', 'session-1');
      expect(scope.user, isNull);
      expect(scope.tags, isEmpty);
    });
  });

  test('trackBreadcrumb', () {
    final b = trackBreadcrumb('export_done', {'duration_ms': 1200}, 1795748400000);
    expect(b.category, 'hachi.track');
    expect(b.message, 'export_done');
    expect(b.data, {'duration_ms': 1200});
    expect(b.timestamp.millisecondsSinceEpoch, 1795748400000);
    expect(trackBreadcrumb('a', const {}, 0).data, isNull);
  });
}
