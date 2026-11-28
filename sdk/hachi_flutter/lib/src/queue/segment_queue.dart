import 'dart:async';
import 'dart:collection';
import 'dart:convert';
import 'dart:io';
import 'dart:math';
import 'dart:typed_data';

import 'deps.dart';
import 'limits.dart';
import 'segment.dart';
import 'state_store.dart';

/// Limits and knobs of [SegmentQueue]. Defaults follow docs/flutter-sdk.md
/// section 4 and the queue benchmark.
class QueueConfig {
  const QueueConfig({
    this.maxSegmentRecords = 50,
    this.maxSegmentBytes = 64 << 10,
    this.maxSegmentAge = const Duration(seconds: 10),
    this.maxTotalBytes = 5 << 20,
    this.retention = const Duration(days: 14),
    this.maxDeadSegments = 20,
    this.maxBufferedBytes = 1 << 20,
    this.maxLineBytes = 64 << 10,
    this.writeRetryDelay = const Duration(seconds: 1),
  });

  /// Seal after this many records (ctx not counted).
  final int maxSegmentRecords;

  /// Seal once the segment file reaches this size.
  final int maxSegmentBytes;

  /// Seal this long after the first record was written to the segment.
  final Duration maxSegmentAge;

  /// Cap of `q/` (sealed + open); over it the oldest segments are deleted.
  final int maxTotalBytes;

  /// Sealed segments older than this are deleted.
  final Duration retention;

  /// Cap of `dead/`; over it the oldest dead segments are deleted.
  final int maxDeadSegments;

  /// Cap of encoded records not yet on disk; over it the oldest are dropped.
  final int maxBufferedBytes;

  /// Encoded records longer than this are dropped at enqueue (the server
  /// would reject them line by line anyway).
  final int maxLineBytes;

  /// Delay before retrying after a failed file write.
  final Duration writeRetryDelay;
}

/// Current device context, written as the first line (`{"t":"ctx",…}`) of
/// every segment. Called when a segment gets its first record.
typedef ContextProvider = Map<String, Object?> Function();

/// Opens the `.open` file for appending. Injected by tests to fail writes.
typedef SegmentFileOpener = Future<RandomAccessFile> Function(String path);

Future<RandomAccessFile> _defaultOpener(String path) =>
    File(path).open(mode: FileMode.append);

class _Line {
  _Line(this.seq, this.bytes);
  final int seq;
  final Uint8List bytes;
  int get size => bytes.length + 1; // + newline
}

class _Entry {
  _Entry(this.key, this.name, this.path, this.batchId, this.bytes,
      this.modifiedMs);
  final SegmentKey key;
  final String name;
  final String path;
  final String batchId;
  final int bytes;
  final int modifiedMs;
}

/// The on-disk offline queue (docs/flutter-sdk.md section 4, D16).
///
/// ```
/// <root>/state.json
/// <root>/q/00000042.open             segment being written
/// <root>/q/00000041-<batch id>.seg   sealed, waiting to be sent
/// <root>/dead/…                      segments the origin refused
/// ```
///
/// [enqueue] is synchronous and does no I/O: it encodes the record and puts
/// it in memory. A microtask hands everything enqueued in the same
/// event-loop turn to a single serial write chain, which appends it with one
/// `writeFrom`. Sealing, sending-side mutations and limits all run on the
/// same chain, so file operations never interleave.
///
/// One instance per root directory. Two live instances on the same root are
/// not supported.
class SegmentQueue {
  SegmentQueue._(
    this.root,
    this.state,
    this._context,
    this.config,
    this._now,
    this._timer,
    this._random,
    this._openFile,
  );

  /// Opens (and recovers) the queue under [root].
  ///
  /// Recovery: every `.open` loses its torn last line (counted
  /// [DropReason.corruptLine]) and is sealed, or deleted when no record is
  /// left; leftover `.tmp` files are deleted; numbering continues after the
  /// highest segment; then the retention, size and dead-letter limits run.
  /// Lines are not JSON-validated (the server rejects bad lines one by one).
  static Future<SegmentQueue> open(
    String root, {
    ContextProvider? context,
    QueueConfig config = const QueueConfig(),
    NowMs now = systemNowMs,
    TimerFactory timer = systemTimer,
    Random? random,
    SegmentFileOpener openFile = _defaultOpener,
  }) async {
    await Directory('$root/q').create(recursive: true);
    await Directory('$root/dead').create(recursive: true);
    final state = await StateStore.open('$root/state.json');
    final q = SegmentQueue._(
      root,
      state,
      context ?? () => const {},
      config,
      now,
      timer,
      random ?? Random.secure(),
      openFile,
    );
    await q._recover();
    return q;
  }

  final String root;

  /// `state.json`, including the drop counters.
  final StateStore state;

  final ContextProvider _context;
  final QueueConfig config;
  final NowMs _now;
  final TimerFactory _timer;
  final Random _random;
  final SegmentFileOpener _openFile;

  /// Called on the write chain right after a segment is sealed.
  void Function()? onSealed;

  final _encoder = JsonUtf8Encoder();

  // Memory side.
  final _buffer = ListQueue<_Line>();
  int _bufferBytes = 0;
  int _inflightBytes = 0;
  int _enqueued = 0;
  bool _drainQueued = false;
  bool _closed = false;
  bool _abandoned = false;

  // Disk side (touched only on the chain).
  Future<void> _chain = Future<void>.value();
  final _index = <_Entry>[]; // sealed segments, oldest first
  final _dead = <_Entry>[]; // dead/, oldest first
  int _seq = 1;
  RandomAccessFile? _raf;
  int _openRecords = 0;
  int _openBytes = 0; // committed bytes in the .open file
  bool _repair = false; // a write failed; truncate to _openBytes on reopen
  Timer? _ageTimer;
  Timer? _retryTimer;

  /// Sealed segments waiting in `q/`.
  int get sealedCount => _index.length;

  /// Segments in `dead/`.
  int get deadCount => _dead.length;

  /// Bytes in `q/` (sealed + committed part of the open segment).
  int get totalBytes => _index.fold<int>(0, (s, e) => s + e.bytes) + _openBytes;

  /// Bytes enqueued but not yet on disk.
  int get bufferedBytes => _bufferBytes + _inflightBytes;

  /// Records in the open segment (written, not sealed).
  int get openRecords => _openRecords;

  String get _openPath => '$root/q/${formatSeq(_seq)}.open';

  // ---------------------------------------------------------------------
  // Enqueue (synchronous, no I/O)

  /// Encodes [record] and queues it for the next write. Never throws.
  ///
  /// Returns false when the record was dropped: queue closed, not
  /// encodable ([DropReason.encodeError]) or longer than
  /// [QueueConfig.maxLineBytes] ([DropReason.tooLarge]). When the memory
  /// buffer is over [QueueConfig.maxBufferedBytes] the oldest buffered
  /// records are dropped ([DropReason.bufferOverflow]).
  bool enqueue(Map<String, Object?> record) {
    if (_closed) return false;
    final Uint8List bytes;
    try {
      final out = _encoder.convert(record);
      bytes = out is Uint8List ? out : Uint8List.fromList(out);
    } catch (_) {
      state.addDropped(DropReason.encodeError);
      return false;
    }
    if (bytes.length > config.maxLineBytes) {
      state.addDropped(DropReason.tooLarge);
      return false;
    }
    final line = _Line(++_enqueued, bytes);
    _buffer.add(line);
    _bufferBytes += line.size;
    _enforceBufferCap();
    if (!_drainQueued) {
      _drainQueued = true;
      scheduleMicrotask(_queueDrain);
    }
    return true;
  }

  void _enforceBufferCap() {
    var dropped = 0;
    while (_bufferBytes + _inflightBytes > config.maxBufferedBytes &&
        _buffer.length > 1) {
      _bufferBytes -= _buffer.removeFirst().size;
      dropped++;
    }
    state.addDropped(DropReason.bufferOverflow, dropped);
  }

  void _queueDrain() {
    _run(() {
      _drainQueued = false;
      return _drain(null);
    });
  }

  // ---------------------------------------------------------------------
  // Chain

  Future<T> _run<T>(Future<T> Function() op) {
    final done = Completer<T>();
    _chain = _chain.then((_) async {
      if (_abandoned) return; // simulated kill: never completes
      try {
        done.complete(await op());
      } catch (e, st) {
        done.completeError(e, st);
      }
    });
    return done.future;
  }

  /// Completes when everything enqueued before this call is written to the
  /// open segment (or the write failed and the records went back to the
  /// buffer).
  Future<void> flushWrites() {
    final upTo = _enqueued;
    return _run(() => _drain(upTo));
  }

  /// Writes everything enqueued before this call, then seals the open
  /// segment if it has records. Used for `flush()` and app-to-background.
  Future<void> seal() {
    final upTo = _enqueued;
    return _run(() async {
      await _drain(upTo);
      await _sealOpen();
    });
  }

  Future<void> _drain(int? upTo) async {
    bool due() =>
        _buffer.isNotEmpty && (upTo == null || _buffer.first.seq <= upTo);
    while (due()) {
      if (_openRecords >= config.maxSegmentRecords ||
          _openBytes >= config.maxSegmentBytes) {
        await _sealOpen(); // an earlier seal failed
        if (_openRecords > 0) return;
      }
      if (!await _ensureOpen()) return;
      final builder = BytesBuilder(copy: false);
      final taken = <_Line>[];
      var records = _openRecords;
      var bytes = _openBytes;
      if (records == 0 && bytes == 0) {
        final ctx = _encodeCtx();
        builder
          ..add(ctx)
          ..addByte(0x0a);
        bytes += ctx.length + 1;
      }
      while (due() &&
          records < config.maxSegmentRecords &&
          bytes < config.maxSegmentBytes) {
        final line = _buffer.removeFirst();
        _bufferBytes -= line.size;
        _inflightBytes += line.size;
        builder
          ..add(line.bytes)
          ..addByte(0x0a);
        taken.add(line);
        records++;
        bytes += line.size;
      }
      var inflight = 0;
      for (final l in taken) {
        inflight += l.size;
      }
      try {
        await _raf!.writeFrom(builder.takeBytes());
      } catch (_) {
        _inflightBytes -= inflight;
        for (final l in taken.reversed) {
          _buffer.addFirst(l);
          _bufferBytes += l.size;
        }
        _enforceBufferCap();
        await _onWriteFailure();
        return;
      }
      _inflightBytes -= inflight;
      final first = _openRecords == 0;
      _openRecords = records;
      _openBytes = bytes;
      if (first) {
        _ageTimer?.cancel();
        _ageTimer = _timer(config.maxSegmentAge, () {
          _ageTimer = null;
          _run(_sealOpen);
        });
      }
      if (records >= config.maxSegmentRecords ||
          bytes >= config.maxSegmentBytes) {
        await _sealOpen();
      }
    }
  }

  Uint8List _encodeCtx() {
    Map<String, Object?> ctx;
    try {
      ctx = _context();
    } catch (_) {
      ctx = const {};
    }
    try {
      // "t" first so isCtxLine() recognises the line.
      final out = _encoder
          .convert(<String, Object?>{'t': 'ctx', ...ctx}..['t'] = 'ctx');
      return out is Uint8List ? out : Uint8List.fromList(out);
    } catch (_) {
      return Uint8List.fromList(utf8.encode('{"t":"ctx"}'));
    }
  }

  /// Opens the `.open` file when needed. After a failed write it truncates
  /// the file back to the last committed byte so a torn write never glues
  /// onto the next line. False when the file cannot be opened.
  Future<bool> _ensureOpen() async {
    if (_raf != null) return true;
    try {
      final raf = await _openFile(_openPath);
      if (_repair) {
        await raf.truncate(_openBytes);
        await raf.setPosition(_openBytes);
        _repair = false;
      }
      _raf = raf;
      return true;
    } catch (_) {
      await _onWriteFailure();
      return false;
    }
  }

  Future<void> _onWriteFailure() async {
    final raf = _raf;
    _raf = null;
    _repair = true;
    if (raf != null) {
      try {
        await raf.close();
      } catch (_) {}
    }
    if (_closed) return;
    _retryTimer ??= _timer(config.writeRetryDelay, () {
      _retryTimer = null;
      if (_buffer.isNotEmpty && !_drainQueued) {
        _drainQueued = true;
        _queueDrain();
      }
    });
  }

  Future<void> _sealOpen() async {
    _ageTimer?.cancel();
    _ageTimer = null;
    if (_raf == null && _openBytes == 0 && !_repair) return;
    if (_repair && !await _ensureOpen()) return;
    final raf = _raf;
    _raf = null;
    if (raf != null) {
      try {
        await raf.close();
      } catch (_) {}
    }
    final openPath = _openPath;
    if (_openRecords == 0) {
      await _tryDelete(openPath);
      _resetOpen();
      return;
    }
    final id = uuidV4(_random);
    final key = [_seq];
    final name = '${formatKey(key)}-$id.seg';
    final path = '$root/q/$name';
    try {
      await File(openPath).rename(path);
    } catch (_) {
      // Keep appending to the same .open; seal again later.
      _repair = true;
      return;
    }
    _insert(_Entry(key, name, path, id, _openBytes, _now()));
    _seq++;
    _resetOpen();
    await _enforceLimits();
    onSealed?.call();
  }

  void _resetOpen() {
    _openRecords = 0;
    _openBytes = 0;
    _repair = false;
  }

  void _insert(_Entry e) {
    _index
      ..add(e)
      ..sort((a, b) => compareKeys(a.key, b.key));
  }

  // ---------------------------------------------------------------------
  // Limits

  Future<void> _enforceLimits() async {
    await _expire();
    while (totalBytes > config.maxTotalBytes && _index.isNotEmpty) {
      final e = _index.removeAt(0);
      state.addDropped(DropReason.overCapacity, await _recordsOf(e.path));
      await _tryDelete(e.path);
    }
  }

  Future<void> _expire() async {
    final cutoff = _now() - config.retention.inMilliseconds;
    for (final e in List.of(_index)) {
      if (e.modifiedMs < cutoff) {
        _index.remove(e);
        state.addDropped(DropReason.expired, await _recordsOf(e.path));
        await _tryDelete(e.path);
      }
    }
  }

  Future<void> _enforceDeadCap() async {
    while (_dead.length > config.maxDeadSegments) {
      final e = _dead.removeAt(0);
      state.addDropped(DropReason.deadLetter, await _recordsOf(e.path));
      await _tryDelete(e.path);
    }
  }

  Future<int> _recordsOf(String path) async {
    try {
      return countLines(await File(path).readAsBytes()).$2;
    } catch (_) {
      return 0;
    }
  }

  // ---------------------------------------------------------------------
  // Sender interface

  /// The oldest sealed segment with its content, or null when `q/` has
  /// none. Expired segments are deleted (and counted) first.
  Future<Segment?> peekOldest() => _run(() async {
        await _expire();
        while (_index.isNotEmpty) {
          final e = _index.first;
          final Uint8List data;
          try {
            data = await File(e.path).readAsBytes();
          } catch (_) {
            _index.removeAt(0); // vanished
            continue;
          }
          final (lines, records) = countLines(data);
          return Segment(
            name: e.name,
            path: e.path,
            batchId: e.batchId,
            data: data,
            lines: lines,
            records: records,
            modifiedMs: e.modifiedMs,
          );
        }
        return null;
      });

  /// Deletes [s] after a successful send. No-op when it is already gone.
  Future<void> remove(Segment s) => _run(() async {
        _index.removeWhere((e) => e.name == s.name);
        await _tryDelete(s.path);
      });

  /// Moves [s] to `dead/` and counts its records under [reason]; then
  /// trims `dead/` to [QueueConfig.maxDeadSegments].
  Future<void> moveToDead(Segment s, {required String reason}) =>
      _run(() async {
        final i = _index.indexWhere((e) => e.name == s.name);
        if (i < 0) return;
        final e = _index.removeAt(i);
        final path = '$root/dead/${e.name}';
        try {
          await File(e.path).rename(path);
        } catch (_) {
          return;
        }
        state.addDropped(reason, s.records);
        _dead.add(_Entry(e.key, e.name, path, e.batchId, e.bytes, _now()));
        await _enforceDeadCap();
      });

  /// Splits [s] into two segments with half the records each, each with the
  /// original `ctx` line and a new batch id, in the same place in the send
  /// order. False (and nothing changed) when [s] has fewer than 2 records
  /// or is gone.
  Future<bool> split(Segment s) => _run(() async {
        final i = _index.indexWhere((e) => e.name == s.name);
        if (i < 0) return false;
        final e = _index[i];
        final data = s.data;
        final ranges = lineRanges(data);
        Uint8List? ctx;
        var records = ranges;
        if (ranges.isNotEmpty && isCtxLine(data, ranges[0].$1, ranges[0].$2)) {
          ctx = Uint8List.sublistView(data, ranges[0].$1, ranges[0].$2);
          records = ranges.sublist(1);
        }
        if (records.length < 2) return false;
        final mid = (records.length + 1) ~/ 2;
        final halves = [records.sublist(0, mid), records.sublist(mid)];
        final created = <_Entry>[];
        for (var h = 0; h < 2; h++) {
          final b = BytesBuilder(copy: false);
          if (ctx != null) {
            b
              ..add(ctx)
              ..addByte(0x0a);
          }
          for (final (st, en) in halves[h]) {
            b
              ..add(Uint8List.sublistView(data, st, en))
              ..addByte(0x0a);
          }
          final bytes = b.takeBytes();
          final key = [...e.key, h];
          final id = uuidV4(_random);
          final name = '${formatKey(key)}-$id.seg';
          final path = '$root/q/$name';
          try {
            final tmp = File('$path.tmp');
            await tmp.writeAsBytes(bytes);
            await tmp.setLastModified(
                DateTime.fromMillisecondsSinceEpoch(e.modifiedMs));
            await tmp.rename(path);
          } catch (_) {
            for (final c in created) {
              await _tryDelete(c.path);
            }
            return false;
          }
          created.add(_Entry(key, name, path, id, bytes.length, e.modifiedMs));
        }
        _index.removeAt(i);
        await _tryDelete(e.path);
        created.forEach(_insert);
        return true;
      });

  /// Deletes everything queued: memory buffer, open segment, `q/`, `dead/`
  /// and the drop counters (opt-out). Nothing is counted. Records enqueued
  /// after this call are kept.
  Future<void> clear() {
    _bufferBytes = 0;
    _buffer.clear();
    return _run(() async {
      _ageTimer?.cancel();
      _ageTimer = null;
      final raf = _raf;
      _raf = null;
      if (raf != null) {
        try {
          await raf.close();
        } catch (_) {}
      }
      await _tryDelete(_openPath);
      _resetOpen();
      for (final e in [..._index, ..._dead]) {
        await _tryDelete(e.path);
      }
      _index.clear();
      _dead.clear();
      state.clearStats();
    });
  }

  /// Writes everything still in memory, closes the open file (it stays
  /// `.open` and is sealed by the next start-up) and flushes `state.json`.
  /// [enqueue] returns false afterwards.
  Future<void> close() async {
    if (_closed) return;
    _closed = true;
    _retryTimer?.cancel();
    _retryTimer = null;
    await _run(() async {
      _ageTimer?.cancel();
      _ageTimer = null;
      await _drain(null);
      // Writes still failing: what is left is lost, and counted.
      state.addDropped(DropReason.bufferOverflow, _buffer.length);
      _buffer.clear();
      _bufferBytes = 0;
      final raf = _raf;
      _raf = null;
      if (raf != null) {
        try {
          await raf.close();
        } catch (_) {}
      }
    });
    await state.flush();
  }

  /// Test hook simulating a killed process: every queued and future chain
  /// operation is skipped, files are left exactly as they are.
  void debugAbandon() {
    _abandoned = true;
    _closed = true;
    _ageTimer?.cancel();
    _retryTimer?.cancel();
  }

  // ---------------------------------------------------------------------
  // Recovery

  Future<void> _recover() async {
    var maxSeq = 0;
    final opens = <(int, File)>[];
    await for (final f in Directory('$root/q').list()) {
      if (f is! File) continue;
      final name = f.uri.pathSegments.last;
      if (name.endsWith('.tmp')) {
        await _tryDelete(f.path);
        continue;
      }
      final open = parseOpenName(name);
      if (open != null) {
        opens.add((open, f));
        maxSeq = max(maxSeq, open);
        continue;
      }
      final sealed = parseSealedName(name);
      if (sealed == null) continue;
      final st = await f.stat();
      _index.add(_Entry(sealed.key, name, f.path, sealed.batchId, st.size,
          st.modified.millisecondsSinceEpoch));
      maxSeq = max(maxSeq, sealed.key.first);
    }
    await for (final f in Directory('$root/dead').list()) {
      if (f is! File) continue;
      final name = f.uri.pathSegments.last;
      final sealed = parseSealedName(name);
      if (sealed == null) continue;
      final st = await f.stat();
      _dead.add(_Entry(sealed.key, name, f.path, sealed.batchId, st.size,
          st.modified.millisecondsSinceEpoch));
    }
    _dead.sort((a, b) {
      final c = a.modifiedMs.compareTo(b.modifiedMs);
      return c != 0 ? c : compareKeys(a.key, b.key);
    });
    opens.sort((a, b) => a.$1.compareTo(b.$1));
    for (final (seq, f) in opens) {
      await _recoverOpen(seq, f);
    }
    _index.sort((a, b) => compareKeys(a.key, b.key));
    _seq = maxSeq + 1;
    await _enforceLimits();
    await _enforceDeadCap();
  }

  Future<void> _recoverOpen(int seq, File f) async {
    try {
      final st = await f.stat();
      var data = await f.readAsBytes();
      final lastNl = data.lastIndexOf(0x0a);
      final keep = lastNl + 1;
      if (keep < data.length) {
        state.addDropped(DropReason.corruptLine);
        final raf = await f.open(mode: FileMode.append);
        try {
          await raf.truncate(keep);
        } finally {
          await raf.close();
        }
        data = Uint8List.sublistView(data, 0, keep);
      }
      final (_, records) = countLines(data);
      if (records == 0) {
        await _tryDelete(f.path);
        return;
      }
      final id = uuidV4(_random);
      final key = [seq];
      final name = '${formatKey(key)}-$id.seg';
      final path = '$root/q/$name';
      await f.rename(path);
      await File(path).setLastModified(st.modified);
      _index.add(_Entry(key, name, path, id, data.length,
          st.modified.millisecondsSinceEpoch));
    } catch (_) {
      // Unreadable: leave it; the next start tries again.
    }
  }

  Future<void> _tryDelete(String path) async {
    try {
      await File(path).delete();
    } catch (_) {}
  }
}
