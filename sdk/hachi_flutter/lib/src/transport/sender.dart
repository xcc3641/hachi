import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math';
import 'dart:typed_data';

import '../queue/queue.dart';
import '../version.dart';
import 'classify.dart';

/// Endpoint, credentials, timeouts and back-off of a [Sender].
class SenderConfig {
  const SenderConfig({
    required this.endpoint,
    required this.apiKey,
    this.connectTimeout = const Duration(seconds: 10),
    this.requestTimeout = const Duration(seconds: 30),
    this.baseBackoff = const Duration(seconds: 5),
    this.maxBackoff = const Duration(minutes: 10),
    this.maxLongBackoff = const Duration(hours: 1),
    this.minRetryAfter = const Duration(seconds: 1),
    this.jitter = 0.2,
  });

  /// Server base URL, e.g. `https://hachi.example.com`. `/v1/batch` is
  /// appended to its path.
  final Uri endpoint;

  /// Ingest key `hk_pub_…`.
  final String apiKey;

  final Duration connectTimeout;

  /// Whole attempt: connect, upload, response headers and body.
  final Duration requestTimeout;

  /// First delay after a failure; doubles per consecutive failure.
  final Duration baseBackoff;

  /// Cap for [OutcomeKind.retry].
  final Duration maxBackoff;

  /// Cap for [OutcomeKind.retryLong], and for `Retry-After`.
  final Duration maxLongBackoff;

  /// Floor for `Retry-After` (a `0` must not turn into a busy loop).
  final Duration minRetryAfter;

  /// Each delay is shortened by up to this fraction, at random.
  final double jitter;

  Uri get batchUri {
    final base = endpoint.path.endsWith('/')
        ? endpoint.path.substring(0, endpoint.path.length - 1)
        : endpoint.path;
    return endpoint.replace(path: '$base/v1/batch');
  }
}

enum SenderStatus { idle, sending, waiting, paused, closed }

/// Sends sealed segments oldest first, one request at a time
/// (docs/flutter-sdk.md section 5).
///
/// All attempts run on one serial chain: [flush], [foreground] and the
/// triggers from sealing and from the back-off timer queue behind the
/// attempt in flight (a request made while another one is still waiting to
/// start joins it), so there is never more than one request and never a
/// busy loop.
///
/// Segments leave `q/` only on a 2xx, on `dead/` (origin 400, or 413 on a
/// single record) and through the queue's own limits.
class Sender {
  Sender(
    this.queue,
    this.config, {
    HttpClient Function()? httpClient,
    NowMs now = systemNowMs,
    TimerFactory timer = systemTimer,
    Random? random,
  })  : _newClient = httpClient ?? HttpClient.new,
        _now = now,
        _timer = timer,
        _random = random ?? Random() {
    queue.onSealed = _onSealed;
  }

  final SegmentQueue queue;
  final SenderConfig config;
  final HttpClient Function() _newClient;
  final NowMs _now;
  final TimerFactory _timer;
  final Random _random;

  /// Called after every attempt (tests, debug logging).
  void Function(Segment segment, Outcome outcome)? onOutcome;

  HttpClient? _client;
  Future<void> _tail = Future<void>.value();
  Future<void>? _waiting;
  bool _waitingForce = false;
  bool _sending = false;
  bool _again = false;
  bool _paused = false;
  bool _closed = false;
  int _failures = 0;
  int? _nextAttemptAtMs; // back-off: automatic triggers wait for it
  int? _holdUntilMs; // Retry-After: every trigger waits for it
  Duration? _lastDelay;
  Timer? _backoffTimer;

  /// Consecutive failed attempts (reset by a 2xx).
  int get failures => _failures;

  /// Delay chosen after the last failure.
  Duration? get lastDelay => _lastDelay;

  int? get nextAttemptAtMs => _nextAttemptAtMs;

  bool get isPaused => _paused;

  SenderStatus get status {
    if (_closed) return SenderStatus.closed;
    if (_paused) return SenderStatus.paused;
    if (_sending) return SenderStatus.sending;
    if (_nextAttemptAtMs != null) return SenderStatus.waiting;
    return SenderStatus.idle;
  }

  /// Seals the open segment, then sends everything queued. Ignores the
  /// exponential back-off but not `Retry-After` or a pause. Completes when
  /// this send pass is over, whatever happened; never throws.
  Future<void> flush() async {
    // Request first: the trigger fired by this seal joins the same pass
    // instead of making a second attempt. The pass's first queue call is
    // chained after the seal, so it sees the new segment.
    final pass = _request(force: true);
    try {
      await queue.seal();
    } catch (_) {}
    await pass;
  }

  /// App came to the foreground: same as [flush] without sealing.
  Future<void> foreground() => _request(force: true);

  /// Automatic trigger: does nothing while backing off.
  Future<void> send() => _request(force: false);

  /// Stops timers, waits for the attempt in flight, closes the HTTP client.
  Future<void> close() async {
    _closed = true;
    _backoffTimer?.cancel();
    _backoffTimer = null;
    if (queue.onSealed == _onSealed) queue.onSealed = null;
    await _tail;
    _client?.close(force: true);
    _client = null;
  }

  void _onSealed() {
    if (_sending) {
      _again = true; // the pass in flight looks once more before ending
    } else {
      unawaited(_request(force: false));
    }
  }

  Future<void> _request({required bool force}) {
    if (_closed) return Future<void>.value();
    _waitingForce = _waitingForce || force;
    return _waiting ??= _tail = _tail.then((_) {
      _waiting = null;
      final f = _waitingForce;
      _waitingForce = false;
      return _pass(f);
    });
  }

  Future<void> _pass(bool force) async {
    if (_closed || _paused) return;
    final now = _now();
    if (_holdUntilMs != null && now < _holdUntilMs!) return;
    if (!force && _nextAttemptAtMs != null && now < _nextAttemptAtMs!) return;
    _sending = true;
    _again = false;
    try {
      while (!_closed) {
        final seg = await queue.peekOldest();
        if (seg == null) {
          if (!_again) return;
          _again = false;
          continue;
        }
        final outcome = await _attempt(seg);
        onOutcome?.call(seg, outcome);
        if (!await _apply(seg, outcome)) return;
      }
    } catch (e) {
      // Unexpected: treat as temporary, keep everything.
      _scheduleRetry(Outcome(OutcomeKind.retry, 'error: ${e.runtimeType}'));
    } finally {
      _sending = false;
    }
  }

  /// Applies [o]; true to continue with the next segment.
  Future<bool> _apply(Segment seg, Outcome o) async {
    switch (o.kind) {
      case OutcomeKind.success:
        await queue.remove(seg);
        final statsId = _statsId;
        for (final r in o.rejected) {
          if (r.id != null && r.id == statsId) continue;
          queue.state.addDropped(DropReason.rejected(r.reason));
        }
        if (statsId != null) queue.state.ackStats(statsId);
        _failures = 0;
        _lastDelay = null;
        _nextAttemptAtMs = null;
        _holdUntilMs = null;
        _backoffTimer?.cancel();
        _backoffTimer = null;
        return true;
      case OutcomeKind.split:
        if (!await queue.split(seg)) {
          await queue.moveToDead(seg, reason: DropReason.tooLarge);
        }
        return true;
      case OutcomeKind.dead:
        await queue.moveToDead(seg, reason: DropReason.badBatch);
        return true;
      case OutcomeKind.pause:
        _paused = true;
        _backoffTimer?.cancel();
        _backoffTimer = null;
        return false;
      case OutcomeKind.retry:
      case OutcomeKind.retryLong:
        _scheduleRetry(o);
        return false;
    }
  }

  void _scheduleRetry(Outcome o) {
    final delay = _backoffDelay(o);
    _lastDelay = delay;
    final at = _now() + delay.inMilliseconds;
    _nextAttemptAtMs = at;
    _holdUntilMs = o.retryAfter != null ? at : null;
    _backoffTimer?.cancel();
    _backoffTimer = _timer(delay, () {
      _backoffTimer = null;
      _nextAttemptAtMs = null;
      _holdUntilMs = null;
      unawaited(_request(force: false));
    });
  }

  /// Counts one more failure and returns the delay before the next try:
  /// `Retry-After` when given (clamped to [SenderConfig.minRetryAfter] …
  /// [SenderConfig.maxLongBackoff]), otherwise base × 2^(failures−1) capped
  /// per kind, shortened by up to [SenderConfig.jitter].
  Duration _backoffDelay(Outcome o) {
    _failures++;
    final ra = o.retryAfter;
    if (ra != null) {
      return Duration(
        milliseconds: ra.inMilliseconds.clamp(
          config.minRetryAfter.inMilliseconds,
          config.maxLongBackoff.inMilliseconds,
        ),
      );
    }
    final capMs = (o.kind == OutcomeKind.retryLong
            ? config.maxLongBackoff
            : config.maxBackoff)
        .inMilliseconds;
    var ms = config.baseBackoff.inMilliseconds;
    for (var i = 1; i < _failures && ms < capMs; i++) {
      ms *= 2;
    }
    ms = min(ms, capMs);
    final cut = (ms * config.jitter * _random.nextDouble()).round();
    return Duration(milliseconds: ms - cut);
  }

  String? _statsId;

  Future<Outcome> _attempt(Segment seg) async {
    final stats = queue.state.takeStatsRecord(
      nowMs: _now(),
      newId: () => uuidV4(_random),
    );
    _statsId = stats?['id'] as String?;
    final body = BytesBuilder(copy: false)..add(seg.data);
    if (seg.data.isNotEmpty && seg.data.last != 0x0a) body.addByte(0x0a);
    if (stats != null) {
      body
        ..add(utf8.encode(jsonEncode(stats)))
        ..addByte(0x0a);
    }
    final gz = gzip.encode(body.takeBytes());
    try {
      final r = await _post(seg.batchId, gz).timeout(config.requestTimeout);
      return classify(r.status, r.headers, r.body,
          now: DateTime.fromMillisecondsSinceEpoch(_now()));
    } on TimeoutException catch (e) {
      _client?.close(force: true);
      _client = null;
      return classify(null, const {}, '', error: e);
    } catch (e) {
      return classify(null, const {}, '', error: e);
    }
  }

  Future<({int status, Map<String, String> headers, String body})> _post(
    String batchId,
    List<int> gz,
  ) async {
    final client = _client ??= _newClient()
      ..connectionTimeout = config.connectTimeout
      ..userAgent = sdkUserAgent;
    final req = await client.postUrl(config.batchUri);
    req.headers
      ..set(HttpHeaders.authorizationHeader, 'Bearer ${config.apiKey}')
      ..set('X-Hachi-Batch-Id', batchId)
      ..set('X-Hachi-Sent-At', '${_now()}')
      ..set(HttpHeaders.contentTypeHeader, 'application/x-ndjson')
      ..set(HttpHeaders.contentEncodingHeader, 'gzip')
      ..set(HttpHeaders.userAgentHeader, sdkUserAgent);
    req.contentLength = gz.length;
    req.add(gz);
    final resp = await req.close();
    final headers = <String, String>{};
    resp.headers.forEach((k, v) => headers[k.toLowerCase()] = v.join(', '));
    final bytes = await resp.fold<BytesBuilder>(
      BytesBuilder(copy: false),
      (b, chunk) => b..add(chunk),
    );
    return (
      status: resp.statusCode,
      headers: headers,
      body: utf8.decode(bytes.takeBytes(), allowMalformed: true),
    );
  }
}
