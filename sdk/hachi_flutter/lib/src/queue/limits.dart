import 'dart:convert';

// Mirrors of the /v1/batch limits in pkg/api/batch.go. Keep in sync.

const maxBatchLines = 2000;
const maxLineBytes = 64 << 10;
const maxNameRunes = 128;
const maxProps = 255;
const maxPropsBytes = 32 << 10;

/// Keys of the `dropped` map of an `sdk_stats` record.
///
/// The first six are the constants of pkg/api (`api.Drop*`); the server
/// stores any key, the rest are hachi_flutter's own.
abstract final class DropReason {
  /// Segment older than the retention (14 days) deleted.
  static const expired = 'expired';

  /// Oldest segment deleted because the queue went over its size cap.
  static const overCapacity = 'over_capacity';

  /// Dead-letter segment deleted because `dead/` went over its cap. These
  /// records were already counted once when they entered `dead/`.
  static const deadLetter = 'dead_letter';

  /// Torn last line cut off an `.open` segment during start-up recovery.
  static const corruptLine = 'corrupt_line';

  /// Name or props truncated to the limits (record kept). Used by M2-3.
  static const truncated = 'truncated';

  /// `state.json` unreadable and rebuilt.
  static const stateReset = 'state_reset';

  /// In-memory write buffer over its cap (disk writes failing or stalled);
  /// oldest buffered records dropped.
  static const bufferOverflow = 'buffer_overflow';

  /// Encoded record over [maxLineBytes] (dropped at enqueue), or a
  /// one-record segment that still got 413.
  static const tooLarge = 'too_large';

  /// Record could not be JSON-encoded (NaN, unsupported object).
  static const encodeError = 'encode_error';

  /// Segment moved to `dead/` because the origin answered 400.
  static const badBatch = 'bad_batch';

  /// Record rejected by the server in a 2xx `rejected` list.
  static String rejected(String reason) => 'rejected_$reason';
}

/// The size `api.PropsSize` computes for [p]: the compact JSON encoding of
/// the map without HTML escaping, in UTF-8 bytes, as the Go server sees it
/// after decoding the line Dart's `jsonEncode` produced.
///
/// Byte-for-byte the Dart encoding, except (checked against Go 1.27 by
/// test/queue/wire_golden_test.dart):
/// * U+2028 / U+2029 anywhere (keys and values, nested too): Dart writes
///   them raw (3 bytes), Go writes `\u2028` / `\u2029` (6 bytes) → +3 each.
/// * lone surrogates in top-level keys: Dart writes `\udXXX` (6 bytes); Go
///   decodes keys to U+FFFD and writes it raw (3 bytes) → −3 each. Values
///   are kept as raw JSON by the server, so their escapes stay 6 bytes.
int propsSize(Map<String, Object?>? p) {
  if (p == null) return 0;
  final String text;
  try {
    text = jsonEncode(p);
  } catch (_) {
    return maxPropsBytes + 1; // same as Go for an unencodable value
  }
  var size = utf8Length(text);
  for (var i = 0; i < text.length; i++) {
    final c = text.codeUnitAt(i);
    if (c == 0x2028 || c == 0x2029) size += 3;
  }
  for (final k in p.keys) {
    size += _loneSurrogateDelta(k);
  }
  return size;
}

int _loneSurrogateDelta(String k) {
  var delta = 0;
  for (var i = 0; i < k.length; i++) {
    final c = k.codeUnitAt(i);
    if (c >= 0xd800 && c <= 0xdbff) {
      final next = i + 1 < k.length ? k.codeUnitAt(i + 1) : 0;
      if (next >= 0xdc00 && next <= 0xdfff) {
        i++; // valid pair
      } else {
        delta -= 3;
      }
    } else if (c >= 0xdc00 && c <= 0xdfff) {
      delta -= 3;
    }
  }
  return delta;
}

/// UTF-8 length of [s] as `utf8.encode` would produce it (lone surrogates
/// count as U+FFFD, 3 bytes).
int utf8Length(String s) {
  var n = 0;
  for (var i = 0; i < s.length; i++) {
    final c = s.codeUnitAt(i);
    if (c < 0x80) {
      n += 1;
    } else if (c < 0x800) {
      n += 2;
    } else if (c >= 0xd800 && c <= 0xdbff && i + 1 < s.length) {
      final next = s.codeUnitAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        n += 4;
        i++;
      } else {
        n += 3;
      }
    } else {
      n += 3;
    }
  }
  return n;
}

/// Event-name length in Unicode code points, as the server counts it.
int nameRunes(String name) => name.runes.length;
