import 'dart:convert';
import 'dart:io' show HttpDate;

/// What the sender does with a segment after one `/v1/batch` attempt
/// (docs/flutter-sdk.md section 5).
enum OutcomeKind {
  /// 2xx: delete the segment; count `rejected` reasons.
  success,

  /// Temporary: keep the segment, back off (cap 10 min), honour
  /// `Retry-After`.
  retry,

  /// Temporary, long: an edge said 401/403/404, or the origin said a 4xx
  /// this SDK has no rule for. Keep the segment, back off with cap 1 h.
  retryLong,

  /// Origin said the key is invalid or the project is disabled: stop
  /// sending until the next cold start. Segments stay until they expire.
  pause,

  /// Origin said the batch is unreadable (400): move it to `dead/`.
  dead,

  /// 413: split the segment in half and send again.
  split,
}

/// One rejected line of a 2xx response.
typedef Rejection = ({String? id, String reason});

class Outcome {
  const Outcome(this.kind, this.why,
      {this.retryAfter, this.rejected = const [], this.accepted});

  final OutcomeKind kind;

  /// Short label for logs and tests (`"5xx"`, `"edge 403"` …).
  final String why;

  /// Parsed `Retry-After`, when present and valid.
  final Duration? retryAfter;

  /// `rejected` list of a 2xx body.
  final List<Rejection> rejected;

  /// `accepted` of a 2xx body (ctx lines included), when present.
  final int? accepted;

  @override
  String toString() => 'Outcome($kind, $why, retryAfter: $retryAfter, '
      'rejected: ${rejected.length})';
}

/// Classifies one `/v1/batch` attempt. Pure.
///
/// [status] is null when no response arrived ([error] set: network error,
/// timeout, or any unexpected exception). [headers] use lower-case names.
/// Only responses carrying `X-Hachi: 1` count as the origin's verdict;
/// without it a 4xx may come from Cloudflare, a tunnel or a proxy.
///
/// | response                                   | outcome   |
/// |--------------------------------------------|-----------|
/// | error / no status                          | retry     |
/// | 2xx                                        | success   |
/// | 408, 425, 429, 5xx (incl. CF 520–530)      | retry     |
/// | 413 (any origin)                           | split     |
/// | 401 / 403 / 404 without X-Hachi            | retryLong |
/// | 401 / 403 with X-Hachi                     | pause     |
/// | 400 with X-Hachi                           | dead      |
/// | 404 with X-Hachi                           | retryLong |
/// | other 4xx with X-Hachi                     | retryLong |
/// | other 4xx without X-Hachi (incl. 400)      | retry     |
/// | 1xx / 3xx / anything else                  | retry     |
Outcome classify(
  int? status,
  Map<String, String> headers,
  String body, {
  Object? error,
  DateTime? now,
}) {
  final retryAfter =
      parseRetryAfter(headers['retry-after'], now ?? DateTime.now());
  if (error != null || status == null) {
    return Outcome(OutcomeKind.retry, 'error: ${error.runtimeType}',
        retryAfter: retryAfter);
  }
  final origin = headers['x-hachi']?.trim() == '1';
  if (status >= 200 && status < 300) {
    return Outcome(OutcomeKind.success, '$status',
        rejected: parseRejected(body), accepted: parseAccepted(body));
  }
  if (status == 408 ||
      status == 425 ||
      status == 429 ||
      (status >= 500 && status < 600)) {
    return Outcome(OutcomeKind.retry, '$status', retryAfter: retryAfter);
  }
  if (status == 413) return Outcome(OutcomeKind.split, '413');
  if (status >= 400 && status < 500) {
    if (!origin) {
      if (status == 401 || status == 403 || status == 404) {
        return Outcome(OutcomeKind.retryLong, 'edge $status',
            retryAfter: retryAfter);
      }
      return Outcome(OutcomeKind.retry, 'edge $status', retryAfter: retryAfter);
    }
    if (status == 401 || status == 403) {
      return Outcome(OutcomeKind.pause, 'origin $status');
    }
    if (status == 400) return Outcome(OutcomeKind.dead, 'origin 400');
    // 404 (route missing: old server or wrong endpoint path) and every other
    // origin 4xx: the data is fine, the deployment is not. Keep and wait.
    return Outcome(OutcomeKind.retryLong, 'origin $status',
        retryAfter: retryAfter);
  }
  return Outcome(OutcomeKind.retry, 'unexpected $status',
      retryAfter: retryAfter);
}

/// `Retry-After` as delay-seconds or an HTTP-date; null when absent or
/// unparsable. Dates in the past give zero.
Duration? parseRetryAfter(String? value, DateTime now) {
  if (value == null) return null;
  final v = value.trim();
  if (v.isEmpty) return null;
  final secs = int.tryParse(v);
  if (secs != null) return secs < 0 ? null : Duration(seconds: secs);
  try {
    final at = HttpDate.parse(v);
    final d = at.difference(now);
    return d.isNegative ? Duration.zero : d;
  } catch (_) {
    return null;
  }
}

/// `accepted` of a 2xx `/v1/batch` body; null when absent or unreadable.
int? parseAccepted(String body) {
  try {
    final decoded = jsonDecode(body);
    final n = decoded is Map ? decoded['accepted'] : null;
    return n is int ? n : null;
  } catch (_) {
    return null;
  }
}

/// The `rejected` list of a 2xx `/v1/batch` body. Tolerant: anything
/// unexpected yields an empty list.
List<Rejection> parseRejected(String body) {
  try {
    final decoded = jsonDecode(body);
    if (decoded is! Map) return const [];
    final list = decoded['rejected'];
    if (list is! List) return const [];
    final out = <Rejection>[];
    for (final r in list) {
      if (r is Map && r['reason'] is String) {
        final id = r['id'];
        out.add((id: id is String ? id : null, reason: r['reason'] as String));
      }
    }
    return out;
  } catch (_) {
    return const [];
  }
}
