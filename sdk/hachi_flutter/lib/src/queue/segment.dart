import 'dart:typed_data';

/// A sealed segment handed to the sender by `SegmentQueue.peekOldest`.
///
/// One segment is one `/v1/batch` request: [data] is the NDJSON body
/// (first line `ctx`), [batchId] goes into `X-Hachi-Batch-Id` and stays the
/// same on every retry because it is part of the file name.
class Segment {
  Segment({
    required this.name,
    required this.path,
    required this.batchId,
    required this.data,
    required this.lines,
    required this.records,
    required this.modifiedMs,
  });

  /// File name, e.g. `00000041-<uuid>.seg` or `00000041.0-<uuid>.seg`.
  final String name;
  final String path;
  final String batchId;
  final Uint8List data;

  /// Non-blank lines, `ctx` included.
  final int lines;

  /// Non-blank lines that are not `ctx`.
  final int records;

  /// Last-modified time used for the retention limit.
  final int modifiedMs;

  int get bytes => data.length;

  @override
  String toString() => 'Segment($name, $records records, $bytes B)';
}

/// Sort key of a segment name: `00000041` → [41]; `00000041.0.1` →
/// [41, 0, 1]. Split halves sort right after where their parent stood.
typedef SegmentKey = List<int>;

int compareKeys(SegmentKey a, SegmentKey b) {
  for (var i = 0; i < a.length && i < b.length; i++) {
    final c = a[i].compareTo(b[i]);
    if (c != 0) return c;
  }
  return a.length.compareTo(b.length);
}

String formatSeq(int seq) => seq.toString().padLeft(8, '0');

String formatKey(SegmentKey key) =>
    [formatSeq(key.first), ...key.skip(1).map((p) => '$p')].join('.');

final _sealedName = RegExp(
  r'^(\d+(?:\.\d+)*)-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.seg$',
);
final _openName = RegExp(r'^(\d+)\.open$');

/// Parses `<key>-<uuid>.seg`; null for anything else.
({SegmentKey key, String batchId})? parseSealedName(String name) {
  final m = _sealedName.firstMatch(name);
  if (m == null) return null;
  return (
    key: m.group(1)!.split('.').map(int.parse).toList(),
    batchId: m.group(2)!,
  );
}

/// Parses `<seq>.open`; null for anything else.
int? parseOpenName(String name) {
  final m = _openName.firstMatch(name);
  return m == null ? null : int.parse(m.group(1)!);
}

const _newline = 0x0a;
final _ctxPrefix = '{"t":"ctx"'.codeUnits;

/// True when [line] (no newline) is a `ctx` record as this SDK writes it.
bool isCtxLine(Uint8List data, int start, int end) {
  if (end - start < _ctxPrefix.length) return false;
  for (var i = 0; i < _ctxPrefix.length; i++) {
    if (data[start + i] != _ctxPrefix[i]) return false;
  }
  return true;
}

/// Non-blank line ranges of [data] (`[start, end)`, newline excluded). A
/// trailing line without newline is included.
List<(int, int)> lineRanges(Uint8List data) {
  final out = <(int, int)>[];
  var start = 0;
  for (var i = 0; i <= data.length; i++) {
    if (i == data.length || data[i] == _newline) {
      if (i > start && !_blank(data, start, i)) out.add((start, i));
      start = i + 1;
    }
  }
  return out;
}

bool _blank(Uint8List d, int s, int e) {
  for (var i = s; i < e; i++) {
    final c = d[i];
    if (c != 0x20 && c != 0x09 && c != 0x0d) return false;
  }
  return true;
}

/// (non-blank lines, non-ctx lines) of [data].
(int, int) countLines(Uint8List data) {
  final ranges = lineRanges(data);
  var ctx = 0;
  for (final (s, e) in ranges) {
    if (isCtxLine(data, s, e)) ctx++;
  }
  return (ranges.length, ranges.length - ctx);
}
