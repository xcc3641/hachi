import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:hachi_flutter/src/queue/queue.dart';
import 'package:hachi_flutter/src/transport/transport.dart';
import 'package:test/test.dart';

import '../support/fakes.dart';

const key = 'hk_pub_0123456789abcdef0123456789abcdef';

class Hit {
  Hit(this.headers, this.lines);
  final Map<String, String> headers;
  final List<Map<String, Object?>> lines;

  String get batchId => headers['x-hachi-batch-id']!;
  List<Map<String, Object?>> get records =>
      lines.where((l) => l['t'] != 'ctx' && l['t'] != 'sdk_stats').toList();
  Map<String, Object?>? get stats =>
      lines.where((l) => l['t'] == 'sdk_stats').firstOrNull;
}

typedef Reply = Future<void> Function(HttpRequest req, Hit hit);

/// Local /v1/batch stand-in on 127.0.0.1, random port.
class TestServer {
  TestServer._(this._server) {
    _server.listen(_handle);
  }

  static Future<TestServer> start() async =>
      TestServer._(await HttpServer.bind(InternetAddress.loopbackIPv4, 0));

  final HttpServer _server;
  final hits = <Hit>[];
  final replies = <Reply>[];
  Reply fallback = ok();
  int inFlight = 0;
  int maxInFlight = 0;

  Uri get uri => Uri.parse('http://127.0.0.1:${_server.port}');

  Future<void> _handle(HttpRequest req) async {
    inFlight++;
    maxInFlight = inFlight > maxInFlight ? inFlight : maxInFlight;
    try {
      final body = await req.fold<List<int>>([], (b, c) => b..addAll(c));
      final raw = req.headers.value('content-encoding') == 'gzip'
          ? gzip.decode(body)
          : body;
      final lines = [
        for (final l in utf8.decode(raw).split('\n'))
          if (l.isNotEmpty)
            (() {
              try {
                return jsonDecode(l) as Map<String, Object?>;
              } catch (_) {
                return <String, Object?>{'raw': l};
              }
            })(),
      ];
      final headers = <String, String>{};
      req.headers.forEach((k, v) => headers[k] = v.join(','));
      final hit = Hit(headers, lines);
      hits.add(hit);
      final reply = replies.isNotEmpty ? replies.removeAt(0) : fallback;
      await reply(req, hit);
    } finally {
      inFlight--;
    }
  }

  Future<void> close() => _server.close(force: true);
}

Reply respond(int status,
        {bool origin = true,
        Map<String, String> headers = const {},
        String? body}) =>
    (req, hit) async {
      req.response.statusCode = status;
      if (origin) req.response.headers.set('X-Hachi', '1');
      headers.forEach(req.response.headers.set);
      if (body != null) req.response.write(body);
      await req.response.close();
    };

/// 200 accepting every line, optionally rejecting some by id.
Reply ok({Map<String, String> reject = const {}}) => (req, hit) async {
      final rejected = [
        for (var i = 0; i < hit.lines.length; i++)
          if (reject.containsKey(hit.lines[i]['id']))
            {
              'id': hit.lines[i]['id'],
              'line': i + 1,
              'reason': reject[hit.lines[i]['id']],
            },
      ];
      await respond(200,
          body: jsonEncode({
            'accepted': hit.lines.length - rejected.length,
            'rejected': rejected,
          }))(req, hit);
    };

Reply hangUp() => (req, hit) async {
      final s = await req.response.detachSocket(writeHeaders: false);
      s.destroy();
    };

void main() {
  late Directory dir;
  late TestServer server;
  late FakeTime time;
  late FakeRandom random;
  final opened = <SegmentQueue>[];
  final senders = <Sender>[];

  setUp(() async {
    dir = await tempRoot();
    server = await TestServer.start();
    time = FakeTime();
    random = FakeRandom();
  });

  tearDown(() async {
    for (final s in senders) {
      await s.close();
    }
    for (final q in opened) {
      await q.close();
    }
    senders.clear();
    opened.clear();
    await server.close();
    if (await dir.exists()) await dir.delete(recursive: true);
  });

  Future<SegmentQueue> openQueue([String sub = 'a']) async {
    final q = await SegmentQueue.open('${dir.path}/$sub',
        context: () => {'platform': 'ios', 'sdk': 'hachi_flutter/0.1.0'},
        now: time.now,
        timer: time.timer,
        random: random);
    opened.add(q);
    return q;
  }

  Sender newSender(SegmentQueue q,
      {Uri? endpoint,
      Duration requestTimeout = const Duration(seconds: 30),
      HttpClient Function()? httpClient}) {
    final s = Sender(
      q,
      SenderConfig(
        endpoint: endpoint ?? server.uri,
        apiKey: key,
        requestTimeout: requestTimeout,
      ),
      now: time.now,
      timer: time.timer,
      random: random,
      httpClient: httpClient,
    );
    senders.add(s);
    return s;
  }

  Future<void> fill(SegmentQueue q, int n, {int from = 0}) async {
    for (var i = from; i < from + n; i++) {
      q.enqueue(rec(i, time: time));
    }
    await q.flushWrites();
  }

  /// Lets the back-off timer fire and waits for the pass it started.
  Future<void> elapseAndSend(Sender s, Duration d) async {
    time.elapse(d);
    await s.send();
  }

  test('2xx deletes the segment; request carries the D3 headers', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 3);
    await s.flush();
    expect(server.hits, hasLength(1));
    final h = server.hits.single;
    expect(h.headers['authorization'], 'Bearer $key');
    expect(isUuid(h.batchId), isTrue);
    expect(h.headers['x-hachi-sent-at'], '${time.nowMs}');
    expect(h.headers['content-type'], 'application/x-ndjson');
    expect(h.headers['content-encoding'], 'gzip');
    expect(h.headers['user-agent'], 'hachi_flutter/0.2.0');
    expect(h.lines.first,
        {'t': 'ctx', 'platform': 'ios', 'sdk': 'hachi_flutter/0.1.0'});
    expect(h.records.map((r) => r['i']), [0, 1, 2]);
    expect(await q.peekOldest(), isNull);
    expect(sealedNames('${dir.path}/a'), isEmpty);
    expect(s.status, SenderStatus.idle);
  });

  test('sends oldest first, every segment in one pass', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 120); // 50 + 50 sealed, 20 open
    await s.flush();
    expect(server.hits.map((h) => h.records.length), [50, 50, 20]);
    expect(server.hits.expand((h) => h.records).map((r) => r['i']),
        List.generate(120, (i) => i));
    expect(server.hits.map((h) => h.batchId).toSet(), hasLength(3));
  });

  test('2xx with rejected list: segment deleted, reasons counted', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 3);
    final r0 = rec(0, time: time)['id'] as String;
    final r2 = rec(2, time: time)['id'] as String;
    server.replies.add(ok(reject: {r0: 'bad_id', r2: 'bad_timestamp'}));
    await s.flush();
    expect(await q.peekOldest(), isNull);
    expect(q.state.dropped, {
      'rejected_bad_id': 1,
      'rejected_bad_timestamp': 1,
    });
  });

  test('sdk_stats rides along; cleared after 2xx, same id after a failure',
      () async {
    final q = await openQueue();
    final s = newSender(q);
    q.state.addDropped(DropReason.expired, 2);
    await fill(q, 1);
    server.replies.add(respond(503));
    await s.flush();
    final st1 = server.hits[0].stats!;
    expect(st1['dropped'], {'expired': 2});
    expect(isUuid(st1['id'] as String), isTrue);
    expect(q.state.pendingStats!['id'], st1['id']); // failure: kept
    q.state.addDropped(DropReason.overCapacity); // more drops meanwhile
    await elapseAndSend(s, s.lastDelay!);
    final st2 = server.hits[1].stats!;
    expect(st2, st1); // same record, same id
    expect(q.state.pendingStats, isNull);
    expect(q.state.dropped, {'over_capacity': 1}); // next report
    // A stats line the server itself rejects is not counted again.
    await fill(q, 1, from: 1);
    server.replies.add((req, hit) =>
        ok(reject: {hit.stats!['id'] as String: 'bad_timestamp'})(req, hit));
    await s.flush();
    expect(q.state.dropped, isEmpty);
    expect(q.state.pendingStats, isNull);
  });

  test('5xx: backs off 5 s and resends the same batch id', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 2);
    server.replies.add(respond(503, headers: {'Retry-After': 'x'}));
    await s.flush();
    expect(s.lastDelay, const Duration(seconds: 5));
    expect(s.status, SenderStatus.waiting);
    expect(sealedNames('${dir.path}/a'), hasLength(1));
    // An automatic trigger during the back-off does nothing.
    await s.send();
    expect(server.hits, hasLength(1));
    await elapseAndSend(s, const Duration(seconds: 5));
    expect(server.hits, hasLength(2));
    expect(server.hits[1].batchId, server.hits[0].batchId);
    expect(server.hits[1].records.map((r) => r['i']), [0, 1]);
    expect(sealedNames('${dir.path}/a'), isEmpty);
    expect(s.failures, 0);
  });

  test('Retry-After (seconds) holds even an explicit flush', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 1);
    server.replies.add(respond(429, headers: {'Retry-After': '120'}));
    await s.flush();
    expect(s.lastDelay, const Duration(seconds: 120));
    await s.flush();
    await s.foreground();
    expect(server.hits, hasLength(1));
    await elapseAndSend(s, const Duration(seconds: 120));
    expect(server.hits, hasLength(2));
    expect(await q.peekOldest(), isNull);
  });

  test('Retry-After (HTTP date) is honoured', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 1);
    final at = DateTime.fromMillisecondsSinceEpoch(time.nowMs)
        .add(const Duration(minutes: 3));
    server.replies
        .add(respond(503, headers: {'Retry-After': HttpDate.format(at)}));
    await s.flush();
    // HTTP dates have 1 s resolution.
    expect(s.lastDelay!.inSeconds, inInclusiveRange(179, 180));
  });

  test('edge 403 (no X-Hachi) keeps the segment, long back-off', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 1);
    server.fallback = respond(403, origin: false, body: 'Access denied');
    await s.flush();
    expect(s.status, SenderStatus.waiting);
    expect(s.isPaused, isFalse);
    expect(sealedNames('${dir.path}/a'), hasLength(1));
    expect(deadNames('${dir.path}/a'), isEmpty);
    expect(q.state.dropped, isEmpty);
  });

  test('origin 403 pauses until the next cold start', () async {
    var q = await openQueue();
    var s = newSender(q);
    await fill(q, 1);
    server.fallback =
        respond(403, body: '{"error":{"code":"project_disabled"}}');
    await s.flush();
    expect(s.status, SenderStatus.paused);
    await fill(q, 1, from: 1);
    await s.flush();
    await s.foreground();
    time.elapse(const Duration(hours: 2));
    await s.send();
    expect(server.hits, hasLength(1)); // nothing while paused
    expect(sealedNames('${dir.path}/a'), hasLength(2)); // kept
    // Cold start: a new instance tries once.
    await s.close();
    await q.close();
    opened.remove(q);
    q = await openQueue();
    s = newSender(q);
    server.fallback = ok();
    await s.foreground();
    expect(server.hits, hasLength(3));
    expect(await q.peekOldest(), isNull);
  });

  test('origin 401 pauses too', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 1);
    server.fallback = respond(401);
    await s.flush();
    expect(s.isPaused, isTrue);
  });

  test('origin 400 moves the segment to dead/ and counts bad_batch', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 3);
    await q.seal();
    await fill(q, 1, from: 3);
    server.replies.add(respond(400, body: '{"error":{"code":"bad_batch"}}'));
    await s.flush();
    expect(deadNames('${dir.path}/a'), hasLength(1));
    // Counted, then reported with the next batch and cleared.
    expect(server.hits[1].stats!['dropped'], {'bad_batch': 3});
    expect(q.state.dropped, isEmpty);
    // The next segment still went out in the same pass.
    expect(server.hits, hasLength(2));
    expect(server.hits[1].records.map((r) => r['i']), [3]);
  });

  test('edge 400 (no X-Hachi) is temporary', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 1);
    server.fallback = respond(400, origin: false);
    await s.flush();
    expect(deadNames('${dir.path}/a'), isEmpty);
    expect(s.status, SenderStatus.waiting);
  });

  test('413 splits in half until each part fits', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 5);
    // Too large while a batch has more than 2 records.
    server.fallback = (req, hit) =>
        hit.records.length > 2 ? respond(413)(req, hit) : ok()(req, hit);
    await s.flush();
    final accepted = server.hits
        .where((h) => h.records.length <= 2)
        .expand((h) => h.records)
        .map((r) => r['i']);
    expect(accepted, [0, 1, 2, 3, 4]);
    for (final h in server.hits) {
      expect(h.lines.first['t'], 'ctx');
    }
    expect(server.hits.map((h) => h.batchId).toSet(),
        hasLength(server.hits.length));
    expect(await q.peekOldest(), isNull);
    expect(deadNames('${dir.path}/a'), isEmpty);
    expect(s.failures, 0);
  });

  test('413 on a single record → dead/, counted too_large', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 1);
    server.fallback = respond(413);
    await s.flush();
    expect(deadNames('${dir.path}/a'), hasLength(1));
    expect(q.state.dropped, {'too_large': 1});
  });

  test('flush() is serial: one request at a time, flushes queue up', () async {
    final q = await openQueue();
    final s = newSender(q);
    for (var k = 0; k < 3; k++) {
      await fill(q, 2, from: k * 2);
      await q.seal();
    }
    final gate = Completer<void>();
    server.fallback = (req, hit) async {
      await gate.future;
      await ok()(req, hit);
    };
    final flushes = [s.flush(), s.flush(), s.flush(), s.foreground()];
    while (server.hits.isEmpty) {
      await Future<void>.delayed(const Duration(milliseconds: 5));
    }
    expect(s.status, SenderStatus.sending);
    gate.complete();
    await Future.wait(flushes);
    expect(server.maxInFlight, 1);
    expect(server.hits, hasLength(3)); // no duplicate, no busy loop
    expect(server.hits.expand((h) => h.records).map((r) => r['i']),
        [0, 1, 2, 3, 4, 5]);
  });

  test('back-off: 5 s, 10 s, 20 s … capped at 10 min; 2xx resets', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 1);
    server.fallback = respond(503);
    await s.flush();
    final seen = [s.lastDelay!.inSeconds];
    for (var k = 0; k < 9; k++) {
      await elapseAndSend(s, s.lastDelay!);
      seen.add(s.lastDelay!.inSeconds);
    }
    expect(seen, [5, 10, 20, 40, 80, 160, 320, 600, 600, 600]);
    expect(server.hits, hasLength(10));
    expect(server.hits.map((h) => h.batchId).toSet(), hasLength(1));
    server.fallback = ok();
    await elapseAndSend(s, s.lastDelay!);
    expect(s.failures, 0);
    expect(s.lastDelay, isNull);
    await fill(q, 1, from: 1);
    server.fallback = respond(500);
    await s.flush();
    expect(s.lastDelay, const Duration(seconds: 5));
  });

  test('edge 401/403/404 back-off is capped at 1 h', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 1);
    server.fallback = respond(404, origin: false);
    await s.flush();
    final seen = [s.lastDelay!.inSeconds];
    for (var k = 0; k < 11; k++) {
      await elapseAndSend(s, s.lastDelay!);
      seen.add(s.lastDelay!.inSeconds);
    }
    expect(seen, [5, 10, 20, 40, 80, 160, 320, 640, 1280, 2560, 3600, 3600]);
    expect(sealedNames('${dir.path}/a'), hasLength(1));
  });

  test('jitter shortens each delay by up to 20%', () async {
    final q = await openQueue();
    final s = newSender(q);
    random.value = 0.5;
    await fill(q, 1);
    server.fallback = respond(502, origin: false);
    await s.flush();
    expect(s.lastDelay, const Duration(milliseconds: 4500));
    await elapseAndSend(s, s.lastDelay!);
    expect(s.lastDelay, const Duration(milliseconds: 9000));
    random.value = 0.999;
    await elapseAndSend(s, s.lastDelay!);
    expect(s.lastDelay!.inMilliseconds, greaterThan(16000));
    expect(s.lastDelay!.inMilliseconds, lessThanOrEqualTo(20000));
  });

  test('connection refused is temporary', () async {
    final q = await openQueue();
    final dead = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    final port = dead.port;
    await dead.close(force: true);
    final s = newSender(q, endpoint: Uri.parse('http://127.0.0.1:$port'));
    final outcomes = <Outcome>[];
    s.onOutcome = (_, o) => outcomes.add(o);
    await fill(q, 1);
    await s.flush();
    expect(outcomes.single.kind, OutcomeKind.retry);
    expect(sealedNames('${dir.path}/a'), hasLength(1));
  });

  test('connection dropped mid-request is temporary', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 1);
    server.replies.add(hangUp());
    await s.flush();
    expect(s.status, SenderStatus.waiting);
    await elapseAndSend(s, s.lastDelay!);
    expect(await q.peekOldest(), isNull);
  });

  test('timeout is temporary and the next attempt works', () async {
    final q = await openQueue();
    final s = newSender(q, requestTimeout: const Duration(milliseconds: 300));
    final outcomes = <Outcome>[];
    s.onOutcome = (_, o) => outcomes.add(o);
    await fill(q, 1);
    server.replies.add((req, hit) => Completer<void>().future); // never
    await s.flush();
    expect(outcomes.single.kind, OutcomeKind.retry);
    expect(outcomes.single.why, contains('Timeout'));
    await elapseAndSend(s, s.lastDelay!);
    expect(outcomes.last.kind, OutcomeKind.success);
    expect(await q.peekOldest(), isNull);
  });

  test('unexpected exception is temporary; nothing dropped', () async {
    final q = await openQueue();
    final s = newSender(q, httpClient: () => throw StateError('bug'));
    await fill(q, 2);
    await s.flush();
    expect(s.status, SenderStatus.waiting);
    expect(sealedNames('${dir.path}/a'), hasLength(1));
    expect(q.state.dropped, isEmpty);
  });

  test('sealing triggers a send; foreground skips the back-off', () async {
    final q = await openQueue();
    final s = newSender(q);
    await fill(q, 50); // full segment seals itself → automatic send
    while (server.hits.isEmpty) {
      await Future<void>.delayed(const Duration(milliseconds: 5));
    }
    await s.send();
    expect(await q.peekOldest(), isNull);
    // During a back-off, sealing does not send but foreground does.
    server.replies.add(respond(500));
    await s.flush(); // 0 records open → nothing to seal, nothing sent
    expect(server.hits, hasLength(1));
    await fill(q, 1, from: 50);
    await s.flush();
    expect(server.hits, hasLength(2));
    expect(s.status, SenderStatus.waiting);
    await fill(q, 50, from: 51); // seals while backing off
    await s.send();
    expect(server.hits, hasLength(2));
    await s.foreground();
    expect(server.hits, hasLength(4));
    expect(await q.peekOldest(), isNull);
  });

  group('segments leave q/ only on 2xx, dead/ or the queue limits', () {
    final cases = <String, Reply>{
      '200': ok(),
      '204': respond(204),
      '200 partial': ok(reject: {'*': 'bad_id'}),
      '400 origin': respond(400),
      '400 edge': respond(400, origin: false),
      '401 origin': respond(401),
      '401 edge': respond(401, origin: false),
      '403 origin': respond(403),
      '403 edge': respond(403, origin: false),
      '404 origin': respond(404),
      '404 edge': respond(404, origin: false),
      '408': respond(408),
      '409 origin': respond(409),
      '413': respond(413),
      '425': respond(425),
      '429': respond(429, headers: {'Retry-After': '1'}),
      '500': respond(500),
      '503': respond(503),
      '522 edge': respond(522, origin: false),
      '530 edge': respond(530, origin: false),
      '302': respond(302),
      'hang up': hangUp(),
    };
    const removable = {'200', '204', '200 partial'};
    const deadable = {'400 origin', '413'};

    for (final MapEntry(key: name, value: reply) in cases.entries) {
      test(name, () async {
        final q = await openQueue(name.replaceAll(' ', '_'));
        final s = newSender(q);
        await fill(q, 4);
        server.fallback = reply;
        await s.flush();
        final root = '${dir.path}/${name.replaceAll(' ', '_')}';
        final inQ = queuedIndexes(root).length;
        final inDead = [
          for (final n in deadNames(root))
            ...fileLines('$root/dead/$n').where((l) => l['t'] != 'ctx'),
        ].length;
        final gone = 4 - inQ - inDead;
        if (!removable.contains(name)) expect(gone, 0, reason: 'lost');
        if (!deadable.contains(name)) expect(inDead, 0, reason: 'dead');
        if (removable.contains(name)) expect(gone, 4);
        if (deadable.contains(name)) {
          expect(inDead, 4);
          final pending = q.state.pendingStats?['dropped'] as Map? ?? {};
          final counted = [...q.state.dropped.values, ...pending.values]
              .fold<int>(0, (a, b) => a + (b as int));
          expect(counted, 4);
        }
      });
    }
  });
}
