import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'limits.dart';

/// `state.json`: a small JSON key-value store.
///
/// Values must be JSON-encodable. Changes are coalesced per event-loop turn
/// and written only when the encoded content differs from what is on disk:
/// write `state.json.tmp`, then rename over `state.json`.
///
/// Reserved keys (owned by this class): [droppedKey], [pendingStatsKey].
/// Everything else is free for the caller (distinct id, anonymous id,
/// session, opt-out, super props …).
class StateStore {
  StateStore._(this._file, this._values, this.wasReset, this._lastWritten);

  static const droppedKey = 'dropped';
  static const pendingStatsKey = 'pending_stats';

  /// Opens [path]. A missing file starts empty. An unreadable file (bad
  /// JSON, not an object) starts empty, sets [wasReset] and counts
  /// [DropReason.stateReset]; the caller then regenerates its ids.
  static Future<StateStore> open(String path) async {
    final file = File(path);
    var values = <String, Object?>{};
    var reset = false;
    String? lastWritten;
    if (await file.exists()) {
      try {
        final text = await file.readAsString();
        final decoded = jsonDecode(text);
        if (decoded is Map<String, Object?>) {
          values = decoded;
          lastWritten = text;
        } else {
          reset = true;
        }
      } catch (_) {
        reset = true;
      }
    }
    final store = StateStore._(file, values, reset, lastWritten);
    if (reset) store.addDropped(DropReason.stateReset);
    return store;
  }

  final File _file;
  final Map<String, Object?> _values;

  /// True when `state.json` existed but could not be read.
  final bool wasReset;

  String? _lastWritten;
  bool _scheduled = false;
  Future<void> _chain = Future<void>.value();

  /// Number of times the file was actually written (for tests).
  int writes = 0;

  Object? operator [](String key) => _values[key];

  /// Copy of all values.
  Map<String, Object?> get snapshot =>
      jsonDecode(jsonEncode(_values)) as Map<String, Object?>;

  /// Sets [key]; `null` removes it.
  void set(String key, Object? value) {
    if (value == null) {
      _values.remove(key);
    } else {
      _values[key] = value;
    }
    _schedule();
  }

  void setAll(Map<String, Object?> values) {
    values.forEach((k, v) => v == null ? _values.remove(k) : _values[k] = v);
    _schedule();
  }

  /// Removes everything except the drop counters.
  void clearValues() {
    _values.removeWhere((k, _) => k != droppedKey && k != pendingStatsKey);
    _schedule();
  }

  // --- drop counters (sdk_stats) ---

  /// Unreported drop counts, reason → records.
  Map<String, int> get dropped => _readCounts(_values[droppedKey]);

  /// The `sdk_stats` record waiting for a successful send, if any.
  Map<String, Object?>? get pendingStats {
    final p = _values[pendingStatsKey];
    return p is Map<String, Object?> ? p : null;
  }

  void addDropped(String reason, [int n = 1]) {
    if (n <= 0) return;
    final counts = dropped;
    counts[reason] = (counts[reason] ?? 0) + n;
    _values[droppedKey] = counts;
    _schedule();
  }

  /// The `sdk_stats` record to attach to the next request, or null.
  ///
  /// A pending record is reused as-is (same id, so a retried batch never
  /// double-counts). Otherwise the current counts move into a new pending
  /// record and the counters restart from zero; drops that happen while it
  /// is in flight accumulate for the record after it.
  Map<String, Object?>? takeStatsRecord({
    required int nowMs,
    required String Function() newId,
  }) {
    final pending = pendingStats;
    if (pending != null && _readCounts(pending['dropped']).isNotEmpty) {
      return {'t': 'sdk_stats', ...pending};
    }
    final counts = dropped;
    if (counts.isEmpty) return null;
    final record = <String, Object?>{
      'id': newId(),
      'ts': nowMs,
      'dropped': counts,
    };
    _values[pendingStatsKey] = record;
    _values.remove(droppedKey);
    _schedule();
    return {'t': 'sdk_stats', ...record};
  }

  /// The batch carrying stats record [id] was accepted: forget it.
  void ackStats(String id) {
    if (pendingStats?['id'] == id) {
      _values.remove(pendingStatsKey);
      _schedule();
    }
  }

  /// Drops all counters, reported or not (opt-out).
  void clearStats() {
    _values
      ..remove(droppedKey)
      ..remove(pendingStatsKey);
    _schedule();
  }

  /// Completes when every change made so far is on disk (or failed).
  Future<void> flush() {
    _scheduled = false;
    return _chain = _chain.then((_) => _write());
  }

  void _schedule() {
    if (_scheduled) return;
    _scheduled = true;
    scheduleMicrotask(() {
      if (!_scheduled) return;
      _scheduled = false;
      _chain = _chain.then((_) => _write());
    });
  }

  Future<void> _write() async {
    final text = jsonEncode(_values);
    if (text == _lastWritten) return;
    final tmp = File('${_file.path}.tmp');
    try {
      await tmp.writeAsString(text);
      await tmp.rename(_file.path);
      _lastWritten = text;
      writes++;
    } catch (_) {
      // Left dirty: the next change or flush() writes it again.
    }
  }

  static Map<String, int> _readCounts(Object? raw) {
    final out = <String, int>{};
    if (raw is Map) {
      raw.forEach((k, v) {
        if (k is String && v is int && v > 0) out[k] = v;
      });
    }
    return out;
  }
}
