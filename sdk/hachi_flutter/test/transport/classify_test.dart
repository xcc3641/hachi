import 'dart:async';
import 'dart:io';

import 'package:hachi_flutter/src/transport/transport.dart';
import 'package:test/test.dart';

const origin = {'x-hachi': '1'};
const none = <String, String>{};

typedef Row = ({
  String name,
  int? status,
  Map<String, String> headers,
  String body,
  Object? error,
  OutcomeKind kind,
});

Row row(String name, int? status, OutcomeKind kind,
        {Map<String, String> headers = none,
        String body = '',
        Object? error}) =>
    (
      name: name,
      status: status,
      headers: headers,
      body: body,
      error: error,
      kind: kind,
    );

/// docs/flutter-sdk.md section 5, one or more rows per table line.
final rows = <Row>[
  // 2xx → success
  row('200 origin', 200, OutcomeKind.success,
      headers: origin, body: '{"accepted":3,"rejected":[]}'),
  row('202 no header', 202, OutcomeKind.success),
  row('204 empty body', 204, OutcomeKind.success, headers: origin),
  row('200 with rejected list', 200, OutcomeKind.success,
      headers: origin,
      body:
          '{"accepted":1,"rejected":[{"id":"a","line":2,"reason":"bad_id"}]}'),
  // network error, timeout, 408, 425, 429, 5xx incl. Cloudflare 52x / 530
  row('socket error', null, OutcomeKind.retry,
      error: const SocketException('refused')),
  row('timeout', null, OutcomeKind.retry, error: TimeoutException('t')),
  row('http exception', null, OutcomeKind.retry,
      error: const HttpException('reset')),
  row('408', 408, OutcomeKind.retry),
  row('425', 425, OutcomeKind.retry),
  row('429 origin', 429, OutcomeKind.retry, headers: origin),
  row('429 edge', 429, OutcomeKind.retry),
  row('500 origin', 500, OutcomeKind.retry, headers: origin),
  row('502 edge', 502, OutcomeKind.retry),
  row('503 origin spool_full', 503, OutcomeKind.retry,
      headers: {...origin, 'retry-after': '30'}),
  row('504', 504, OutcomeKind.retry),
  for (final s in [520, 521, 522, 523, 524, 525, 526, 527, 530])
    row('cloudflare $s', s, OutcomeKind.retry),
  row('599', 599, OutcomeKind.retry),
  // 401 / 403 / 404 without X-Hachi → edge, long back-off, keep
  row('401 edge', 401, OutcomeKind.retryLong),
  row('403 edge', 403, OutcomeKind.retryLong),
  row('404 edge', 404, OutcomeKind.retryLong),
  row('403 X-Hachi not 1', 403, OutcomeKind.retryLong,
      headers: {'x-hachi': '0'}),
  // 401 / 403 with X-Hachi → pause
  row('401 origin invalid_key', 401, OutcomeKind.pause, headers: origin),
  row('403 origin project_disabled', 403, OutcomeKind.pause, headers: origin),
  row('403 origin header with spaces', 403, OutcomeKind.pause,
      headers: {'x-hachi': ' 1 '}),
  // 400 with X-Hachi → dead
  row('400 origin bad_batch', 400, OutcomeKind.dead, headers: origin),
  // 413 → split (origin or edge)
  row('413 origin', 413, OutcomeKind.split, headers: origin),
  row('413 edge', 413, OutcomeKind.split),
  // other 4xx without header → retry
  row('400 edge', 400, OutcomeKind.retry),
  row('405 edge', 405, OutcomeKind.retry),
  row('409 edge', 409, OutcomeKind.retry),
  row('451 edge', 451, OutcomeKind.retry),
  // Not in section 5 (decided here): origin 404 and other origin 4xx →
  // long retry, keep.
  row('404 origin', 404, OutcomeKind.retryLong, headers: origin),
  row('405 origin', 405, OutcomeKind.retryLong, headers: origin),
  row('409 origin', 409, OutcomeKind.retryLong, headers: origin),
  row('415 origin', 415, OutcomeKind.retryLong, headers: origin),
  row('422 origin', 422, OutcomeKind.retryLong, headers: origin),
  // unexpected → retry, keep
  row('unexpected exception', null, OutcomeKind.retry,
      error: StateError('bug')),
  row('no status, no error', null, OutcomeKind.retry),
  row('1xx', 101, OutcomeKind.retry),
  row('3xx redirect', 302, OutcomeKind.retry, headers: origin),
  row('nonsense status', 999, OutcomeKind.retry),
];

void main() {
  final now = DateTime.utc(2026, 11, 27, 12);

  group('classify (section 5 table)', () {
    for (final r in rows) {
      test(r.name, () {
        final o =
            classify(r.status, r.headers, r.body, error: r.error, now: now);
        expect(o.kind, r.kind, reason: o.why);
      });
    }
  });

  group('Retry-After', () {
    test('delay-seconds', () {
      final o = classify(429, {...origin, 'retry-after': '120'}, '', now: now);
      expect(o.retryAfter, const Duration(seconds: 120));
    });

    test('HTTP-date', () {
      final at = now.add(const Duration(minutes: 3));
      final o =
          classify(503, {'retry-after': HttpDate.format(at)}, '', now: now);
      expect(o.kind, OutcomeKind.retry);
      expect(o.retryAfter, const Duration(minutes: 3));
    });

    test('HTTP-date in the past → zero', () {
      expect(
          parseRetryAfter(
              HttpDate.format(now.subtract(const Duration(hours: 1))), now),
          Duration.zero);
    });

    test('invalid or negative → ignored', () {
      expect(parseRetryAfter('soon', now), isNull);
      expect(parseRetryAfter('-5', now), isNull);
      expect(parseRetryAfter('', now), isNull);
      expect(parseRetryAfter(null, now), isNull);
    });

    test('kept on edge 403 and network errors too', () {
      expect(classify(403, {'retry-after': '7'}, '', now: now).retryAfter,
          const Duration(seconds: 7));
    });
  });

  group('rejected list', () {
    test('parsed from a 2xx body', () {
      final o = classify(
          200,
          origin,
          '{"accepted":5,"rejected":['
          '{"id":"x","line":3,"reason":"bad_id"},'
          '{"line":4,"reason":"invalid_json"}]}',
          now: now);
      expect(o.accepted, 5);
      expect(o.rejected, [
        (id: 'x', reason: 'bad_id'),
        (id: null, reason: 'invalid_json'),
      ]);
    });

    test('garbage body → success with no rejections', () {
      for (final body in ['', 'not json', '[]', '{"rejected":7}']) {
        final o = classify(200, origin, body, now: now);
        expect(o.kind, OutcomeKind.success);
        expect(o.rejected, isEmpty);
      }
    });
  });
}
