import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:hachi_flutter/hachi_core.dart';
import 'package:test/test.dart';

import '../support/batch_server.dart';
import 'harness.dart';

void main() {
  late Harness h;
  setUp(() async => h = await Harness.start());
  tearDown(() => h.dispose());

  Map<String, Object?>? stats() => h.server.lines
      .where((l) => l['t'] == 'sdk_stats')
      .map((l) => l['dropped'] as Map<String, Object?>)
      .fold<Map<String, Object?>?>(null, (a, b) => {...?a, ...b});

  group('records', () {
    test('interleaved calls arrive in call order with the right content',
        () async {
      final c = await h.open();
      final anon = c.distinctId;
      final t0 = h.time.nowMs;
      c.track('app_open');
      c.registerSuperProperties({'vip_active': true, 'plan': 'free'});
      c.track('export_done', {'duration_ms': 1200, 'plan': 'pro'});
      c.identify('install-1');
      h.time.nowMs += 5;
      c.people.set({'locale': 'ja'});
      c.people.setOnce({'first_seen_at': DateTime.utc(2026, 11, 27, 9)});
      c.people.unset(['notif_channel']);
      c.registerSuperPropertiesOnce({'vip_active': false, 'first_ver': '1.5.2'});
      c.unregisterSuperProperty('plan');
      c.track('paywall_view');
      await c.flush();

      final lines = h.server.lines;
      expect(lines.first, {
        't': 'ctx',
        'platform': 'ios',
        'os': 'iOS',
        'os_version': '18.1',
        'app_version': '1.5.2',
        'build': '27',
        'device_model': 'iPhone16,2',
        'locale': 'ja_JP',
        'tz_offset':
            DateTime.fromMillisecondsSinceEpoch(t0).timeZoneOffset.inMinutes,
        'sdk': 'hachi_flutter/$sdkVersion',
        'env': 'test',
      });
      final r = h.server.records;
      expect(r.map((l) => l['t']), [
        'track',
        'track',
        'identify',
        'people_set',
        'people_set_once',
        'people_unset',
        'track',
      ]);
      final sid = c.sessionId;
      expect(r[0], {
        't': 'track',
        'id': r[0]['id'],
        'ts': t0,
        'n': 'app_open',
        'd': anon,
        's': sid,
      });
      // super props merged at track time, the event's own key wins
      expect(r[1]['p'], {'duration_ms': 1200, 'plan': 'pro', 'vip_active': true});
      expect(r[1]['d'], anon);
      expect(r[2], {
        't': 'identify',
        'id': r[2]['id'],
        'ts': t0,
        'd': 'install-1',
        'a': anon,
      });
      expect(r[3], {
        't': 'people_set',
        'id': r[3]['id'],
        'ts': t0 + 5,
        'd': 'install-1',
        'p': {'locale': 'ja'},
      });
      expect(r[4]['p'], {'first_seen_at': '2026-11-27T09:00:00.000Z'});
      expect(r[5]['k'], ['notif_channel']);
      // registerOnce kept vip_active=true, added first_ver; plan removed
      expect(r[6]['p'], {'vip_active': true, 'first_ver': '1.5.2'});
      expect(r[6]['d'], 'install-1');
      final ids = r.map((l) => l['id'] as String).toSet();
      expect(ids, hasLength(r.length));
      expect(ids.every(uuidRe.hasMatch), isTrue);
      expect(uuidRe.hasMatch(anon), isTrue);
      expect(stats(), isNull);
    });

    test('a record is fixed when it is made', () async {
      final c = await h.open();
      final props = <String, Object?>{'n': 1, 'list': [1]};
      c.registerSuperProperties({'s': 'before'});
      c.track('e', props);
      props['n'] = 2;
      (props['list']! as List).add(2);
      c.registerSuperProperties({'s': 'after'});
      await c.flush();
      expect(h.server.records.single['p'],
          {'n': 1, 'list': [1], 's': 'before'});
    });

    test('identify with the current id queues nothing, also after a restart',
        () async {
      var c = await h.open();
      c.identify('u1');
      c.identify('u1');
      c = await h.restart(c);
      expect(c.distinctId, 'u1');
      c.identify('u1');
      c.track('e');
      await c.flush();
      expect(h.server.records.map((l) => l['t']), ['identify', 'track']);
      expect(h.server.records.last['d'], 'u1');
    });

    test('identify with a new id links the anonymous id again', () async {
      final c = await h.open();
      final anon = c.anonymousId;
      c.identify('u1');
      c.identify('u2');
      await c.flush();
      expect(h.server.records.map((l) => [l['a'], l['d']]), [
        [anon, 'u1'],
        [anon, 'u2'],
      ]);
    });

    test('anonymous id persists across restarts', () async {
      var c = await h.open();
      final anon = c.anonymousId;
      expect(c.distinctId, anon);
      c = await h.restart(c);
      expect(c.anonymousId, anon);
      expect(c.distinctId, anon);
    });

    test('reset: new anonymous id and session, super props cleared or kept',
        () async {
      var c = await h.open();
      c.identify('u1');
      c.registerSuperProperties({'k': 1});
      final anon = c.anonymousId, sid = c.sessionId;
      c.reset();
      expect(c.anonymousId, isNot(anon));
      expect(c.distinctId, c.anonymousId);
      expect(c.sessionId, isNot(sid));
      expect(c.superProperties, isEmpty);
      c.track('a');
      c.registerSuperProperties({'k': 2});
      c.reset(keepSuperProperties: true);
      c.track('b');
      final anon2 = c.anonymousId;
      c = await h.restart(c);
      expect(c.anonymousId, anon2);
      expect(c.superProperties, {'k': 2});
      await c.flush();
      final r = h.server.records;
      expect(r.map((l) => l['t']), ['identify', 'track', 'track']);
      expect(r[1]['p'], isNull);
      expect(r[2]['p'], {'k': 2});
      expect(r[2]['d'], anon2);
      expect(r[1]['s'], isNot(r[2]['s']));
    });

    test('corrupt state.json: new anonymous id, counted', () async {
      var c = await h.open();
      final anon = c.anonymousId;
      await c.close();
      File('${h.root}/state.json').writeAsStringSync('{not json');
      c = await h.open();
      expect(c.anonymousId, isNot(anon));
      expect(uuidRe.hasMatch(c.anonymousId), isTrue);
      c.track('e');
      await c.flush();
      expect(stats(), {'state_reset': 1});
    });

    test('init is idempotent; another key is ignored and reported', () async {
      final c = h.core();
      final f1 = c.init(h.options());
      final f2 = c.init(h.options());
      final f3 = c.init(h.options(apiKey: 'hk_pub_ffffffffffffffffffffffffffffffff'));
      expect(identical(f1, f2), isTrue);
      expect(identical(f1, f3), isTrue);
      await f1;
      expect(h.errors.single, isA<StateError>());
    });

    test('nothing throws; misuse goes to onError', () async {
      final c = await h.open();
      c.identify('');
      c.track('');
      c.track('ok', {'x': Object()});
      await c.flush();
      expect(h.errors, hasLength(2));
      expect(h.server.records.single['n'], 'ok');
      expect(stats(), {'empty_name': 1, 'coerced_value': 1});
    });
  });

  group('before init', () {
    test('calls are kept in order and applied after init', () async {
      final before = DateTime.now().millisecondsSinceEpoch;
      final c = h.core();
      c.track('e0');
      c.registerSuperProperties({'a': 1});
      c.track('e1', {'b': 2});
      c.identify('u1');
      c.people.set({'p': 1});
      c.track('e2');
      expect(c.distinctId, '');
      expect(c.isReady, isFalse);
      final after = DateTime.now().millisecondsSinceEpoch;
      await c.init(h.options());
      expect(c.distinctId, 'u1');
      await c.flush();
      final r = h.server.records;
      expect(r.map((l) => l['n'] ?? l['t']),
          ['e0', 'e1', 'identify', 'people_set', 'e2']);
      expect(r[0]['p'], isNull);
      expect(r[1]['p'], {'b': 2, 'a': 1});
      expect(r[0]['d'], c.anonymousId);
      expect(r[2]['a'], c.anonymousId);
      expect(r[3]['d'], 'u1');
      expect(r[4]['d'], 'u1');
      for (final l in r) {
        expect(l['ts'] as int, inInclusiveRange(before, after));
      }
    });

    test('over 100 records: oldest dropped and counted; identify kept',
        () async {
      final c = h.core();
      for (var i = 0; i < 150; i++) {
        c.track('e', {'i': i});
        if (i == 10) c.identify('u1');
      }
      await c.init(h.options());
      await c.flush();
      final r = h.server.records;
      expect(r.first['t'], 'identify');
      final tracks = r.where((l) => l['t'] == 'track').toList();
      expect(tracks.map((l) => (l['p']! as Map)['i']),
          [for (var i = 50; i < 150; i++) i]);
      expect(tracks.every((l) => l['d'] == 'u1'), isTrue);
      expect(stats(), {'pre_init_overflow': 50});
    });

    test('persisted super properties reach the first event of a cold start',
        () async {
      final c = await h.open();
      c.registerSuperProperties({'vip_active': true});
      await c.close();
      final c2 = h.core();
      c2.track('app_open', {'cold_start': true});
      await c2.init(h.options());
      await c2.flush();
      expect(h.server.records.single['p'],
          {'cold_start': true, 'vip_active': true});
    });

    test('flush before init waits for it; without init returns at once',
        () async {
      final c = h.core();
      await c.flush(); // never initialised: returns
      c.track('e');
      final init = c.init(h.options());
      await c.flush();
      await init;
      expect(h.server.records, hasLength(1));
    });
  });

  group('sessions', () {
    test('30 minutes without activity starts a new session', () async {
      final c = await h.open();
      final changes = <HachiIdentity>[];
      final sub = c.identityChanges.listen(changes.add);
      c.track('a');
      h.time.elapse(const Duration(minutes: 29));
      c.track('b');
      h.time.elapse(const Duration(minutes: 30, seconds: 1));
      c.track('c');
      await c.flush();
      await sub.cancel();
      final s = h.server.records.map((l) => l['s']).toList();
      expect(s[0], s[1]);
      expect(s[2], isNot(s[1]));
      expect(changes.single.sessionId, s[2]);
    });

    test('returning to the foreground is activity', () async {
      final c = await h.open();
      final s0 = c.sessionId;
      h.time.elapse(const Duration(minutes: 20));
      await c.foreground();
      h.time.elapse(const Duration(minutes: 20));
      await c.foreground();
      expect(c.sessionId, s0);
      h.time.elapse(const Duration(minutes: 31));
      await c.foreground();
      expect(c.sessionId, isNot(s0));
    });

    test('session survives a quick restart, not a late one', () async {
      var c = await h.open();
      c.track('a');
      final s0 = c.sessionId;
      h.time.elapse(const Duration(minutes: 5));
      await c.background();
      c = await h.restart(c);
      expect(c.sessionId, s0);
      h.time.elapse(const Duration(minutes: 31));
      c = await h.restart(c);
      expect(c.sessionId, isNot(s0));
    });
  });

  group('opt-out', () {
    test('persisted, clears the queue, drops calls uncounted; optIn resumes',
        () async {
      // Server down: records stay queued.
      final port = h.server.port;
      await h.server.close();
      var c = await h.open();
      c.track('queued', {'x': double.nan});
      await c.flush();
      expect(h.queueFiles(), isNotEmpty);
      await c.optOut();
      expect(c.isOptedOut, isTrue);
      expect(h.queueFiles(), isEmpty);
      final state = jsonDecode(File('${h.root}/state.json').readAsStringSync())
          as Map<String, Object?>;
      expect(state['opted_out'], isTrue);
      expect(state['dropped'], isNull); // counters cleared with the queue
      c.track('dropped', {'y': double.nan});
      c.people.set({'a': 1});
      c.identify('u1');
      c.registerSuperProperties({'s': 1});
      await c.flush();
      expect(h.queueFiles(), isEmpty);
      expect(c.distinctId, c.anonymousId);

      h.server = await BatchServer.start(port: port);
      c = await h.restart(c);
      expect(c.isOptedOut, isTrue);
      c.track('still_dropped');
      await c.optIn();
      expect(c.isOptedOut, isFalse);
      c.track('back');
      await c.flush();
      expect(h.server.records.map((l) => l['n']), ['back']);
      expect(stats(), isNull);
      c = await h.restart(c);
      expect(c.isOptedOut, isFalse);
    });

    test('optOutByDefault: off until optIn', () async {
      final c = await h.open(optOutByDefault: true);
      expect(c.isOptedOut, isTrue);
      c.track('no');
      await c.optIn();
      c.track('yes');
      await c.flush();
      expect(h.server.records.map((l) => l['n']), ['yes']);
    });

    test('clearQueueOnOptOut false keeps the queue unsent until optIn',
        () async {
      final c = await h.open(clearQueueOnOptOut: false);
      c.track('kept');
      await c.optOut();
      await c.background();
      await pumpEventQueue();
      expect(h.server.requests, isEmpty);
      expect(h.queueFiles(), hasLength(1));
      await c.optIn();
      await c.flush();
      expect(h.server.records.map((l) => l['n']), ['kept']);
    });

    test('optOut before init is applied in order', () async {
      final c = h.core();
      c.track('before');
      unawaited(c.optOut());
      expect(c.isOptedOut, isTrue);
      c.track('during');
      await c.init(h.options());
      expect(c.isOptedOut, isTrue);
      await c.optIn();
      await c.flush();
      expect(h.server.requests, isEmpty);
    });
  });

  group('flush', () {
    test('completes after the attempt, also when the server fails', () async {
      final c = await h.open();
      c.track('e');
      await c.flush();
      expect(h.server.records, hasLength(1)); // delivered before completion

      h.server.status = 503;
      c.track('f');
      await c.flush(); // completes, does not throw
      expect(h.queueFiles(), hasLength(1));
      await h.server.close();
      c.track('g');
      await c.flush();
      expect(h.queueFiles(), hasLength(2));
    });
  });

  group('end to end (local server)', () {
    test('NDJSON lines as sent; offline then back: everything delivered',
        () async {
      final port = h.server.port;
      final c = await h.open();
      for (var i = 0; i < 60; i++) {
        c.track('e', {'i': i});
      }
      await c.flush();
      expect(h.server.requests.map((r) => r.length), [51, 11]); // ctx + n
      expect(h.server.batchIds.toSet(), hasLength(2));

      await h.server.close(); // offline
      for (var i = 60; i < 130; i++) {
        c.track('e', {'i': i});
      }
      await c.flush();
      expect(h.queueFiles(), hasLength(2));
      final down = BatchServer.start(port: port);
      final back = await down;
      h.server = back;
      await c.foreground();
      final got = back.records.map((l) => (l['p']! as Map)['i']).toList();
      expect(got, [for (var i = 60; i < 130; i++) i]);
      expect(h.queueFiles(), isEmpty);
    });
  });
}
