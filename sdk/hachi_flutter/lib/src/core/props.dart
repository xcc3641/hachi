import '../queue/queue.dart';

/// Counter keys for value fixes (sent in `sdk_stats.dropped`, the server
/// stores any key). Units: values, except [DropReason.truncated] (records).
abstract final class FixReason {
  /// A value JSON cannot hold (or a non-String map key) was replaced by its
  /// `toString()`.
  static const coerced = 'coerced_value';

  /// NaN or ±Infinity: the key (or list element) was dropped.
  static const nonFinite = 'non_finite_value';

  /// `track` with an empty name: the record was dropped.
  static const emptyName = 'empty_name';

  /// Record-producing call made before `init` finished, dropped because the
  /// pre-init buffer was full.
  static const preInitOverflow = 'pre_init_overflow';
}

/// Nesting deeper than this is replaced by `toString()`.
const maxPropDepth = 32;

final Object _drop = Object();

/// Converts [input] to JSON-safe values (docs/flutter-sdk.md section 3):
///
/// * String, bool, int, finite double: as is.
/// * DateTime: ISO-8601 UTC string.
/// * List (any Iterable) and Map: same structure, converted recursively;
///   non-String map keys become `toString()` (counted).
/// * null: the key is dropped (in lists the element stays null).
/// * NaN / ±Infinity: the key (or element) is dropped, counted.
/// * anything else: `toString()`, counted; dropped if that throws.
///
/// Fix counts are added to [counts]. Key order is kept.
Map<String, Object?> cleanProps(
  Map<String, Object?> input,
  Map<String, int> counts,
) =>
    _cleanMap(input, counts, 0);

Map<String, Object?> _cleanMap(
  Map<Object?, Object?> input,
  Map<String, int> counts,
  int depth,
) {
  final out = <String, Object?>{};
  input.forEach((k, v) {
    final String key;
    if (k is String) {
      key = k;
    } else {
      final s = _string(k);
      if (s == null) return;
      _count(counts, FixReason.coerced);
      key = s;
    }
    if (v == null) return;
    final c = _clean(v, counts, depth);
    if (!identical(c, _drop)) out[key] = c;
  });
  return out;
}

Object? _clean(Object? v, Map<String, int> counts, int depth) {
  if (v == null || v is String || v is bool || v is int) return v;
  if (v is double) {
    if (v.isFinite) return v;
    _count(counts, FixReason.nonFinite);
    return _drop;
  }
  if (v is DateTime) return v.toUtc().toIso8601String();
  if ((v is Map || v is Iterable) && depth < maxPropDepth) {
    if (v is Map) return _cleanMap(v, counts, depth + 1);
    final out = <Object?>[];
    for (final e in v as Iterable) {
      final c = _clean(e, counts, depth + 1);
      if (!identical(c, _drop)) out.add(c);
    }
    return out;
  }
  final s = _string(v);
  if (s == null) return _drop;
  _count(counts, FixReason.coerced);
  return s;
}

String? _string(Object? v) {
  try {
    return v.toString();
  } catch (_) {
    return null;
  }
}

void _count(Map<String, int> counts, String reason) =>
    counts[reason] = (counts[reason] ?? 0) + 1;

/// Applies the server's per-record limits to cleaned props [p]
/// (`api.ValidateRecord`): at most [maxProps] keys (the first ones in
/// insertion order are kept), then at most [maxPropsBytes] by [propsSize]
/// (properties are dropped from the end until it fits).
///
/// Returns the props to send and whether anything was cut.
(Map<String, Object?>, bool) limitProps(Map<String, Object?> p) {
  var m = p;
  var cut = false;
  if (m.length > maxProps) {
    m = Map.fromEntries(m.entries.take(maxProps));
    cut = true;
  }
  if (propsSize(m) <= maxPropsBytes) return (m, cut);
  // The compact encoding is additive: "{" + entries joined by "," + "}",
  // and propsSize's Go corrections are per key / per character.
  final entries = m.entries.toList();
  final sizes = [for (final e in entries) propsSize({e.key: e.value}) - 2];
  var n = entries.length;
  var total = 2 + sizes.fold<int>(0, (a, b) => a + b) + (n - 1);
  while (n > 0 && total > maxPropsBytes) {
    n--;
    total -= sizes[n] + (n > 0 ? 1 : 0);
  }
  return (Map.fromEntries(entries.take(n)), true);
}

/// [name] cut to [maxNameRunes] code points, as the server counts them.
String limitName(String name) {
  if (name.length <= maxNameRunes) return name; // runes ≤ code units
  final runes = name.runes;
  if (runes.length <= maxNameRunes) return name;
  return String.fromCharCodes(runes.take(maxNameRunes));
}
