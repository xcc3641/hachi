import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math';
import 'dart:typed_data';

import 'package:hachi_flutter/src/queue/queue.dart';

/// Hand-driven clock and timers.
class FakeTime {
  FakeTime([int? start]) : nowMs = start ?? 1795748400000;

  int nowMs;
  final _timers = <FakeTimer>[];

  int now() => nowMs;

  Timer timer(Duration d, void Function() cb) {
    final t = FakeTimer(nowMs + d.inMilliseconds, cb, d);
    _timers.add(t);
    return t;
  }

  /// Active timers, earliest first.
  List<FakeTimer> get pending => (_timers.where((t) => t.isActive).toList()
    ..sort((a, b) => a.dueMs.compareTo(b.dueMs)));

  /// Moves the clock forward, firing due timers in order.
  void elapse(Duration d) {
    final target = nowMs + d.inMilliseconds;
    while (true) {
      final due = pending.where((t) => t.dueMs <= target).toList();
      if (due.isEmpty) break;
      final t = due.first;
      nowMs = t.dueMs;
      t.fire();
    }
    nowMs = target;
  }
}

class FakeTimer implements Timer {
  FakeTimer(this.dueMs, this._cb, this.duration);
  final int dueMs;
  final Duration duration;
  final void Function() _cb;
  bool _active = true;
  int _tick = 0;

  void fire() {
    if (!_active) return;
    _active = false;
    _tick++;
    _cb();
  }

  @override
  void cancel() => _active = false;

  @override
  bool get isActive => _active;

  @override
  int get tick => _tick;
}

/// [nextDouble] is fixed; ints come from a seeded generator (UUIDs).
class FakeRandom implements Random {
  FakeRandom([this.value = 0]);
  double value;
  final _r = Random(42);

  @override
  bool nextBool() => _r.nextBool();

  @override
  double nextDouble() => value;

  @override
  int nextInt(int max) => _r.nextInt(max);
}

/// Wraps a real file; can fail writes and counts them.
class TestRaf implements RandomAccessFile {
  TestRaf(this.inner, this.io);
  final RandomAccessFile inner;
  final TestIo io;

  @override
  Future<RandomAccessFile> writeFrom(List<int> buffer,
      [int start = 0, int? end]) async {
    io.writes++;
    if (io.failWrites > 0) {
      io.failWrites--;
      if (io.tornWrite) {
        // Half the bytes reach the file, then the write "fails".
        await inner.writeFrom(buffer, 0, buffer.length ~/ 2);
      }
      throw const FileSystemException('injected write failure');
    }
    await inner.writeFrom(buffer, start, end);
    return this;
  }

  @override
  Future<void> close() => inner.close();

  @override
  Future<RandomAccessFile> truncate(int length) async {
    await inner.truncate(length);
    return this;
  }

  @override
  Future<RandomAccessFile> setPosition(int position) async {
    await inner.setPosition(position);
    return this;
  }

  @override
  dynamic noSuchMethod(Invocation invocation) =>
      throw UnimplementedError('TestRaf: ${invocation.memberName}');
}

class TestIo {
  int writes = 0;
  int opens = 0;
  int failWrites = 0;
  int failOpens = 0;
  bool tornWrite = false;

  Future<RandomAccessFile> open(String path) async {
    opens++;
    if (failOpens > 0) {
      failOpens--;
      throw const FileSystemException('injected open failure');
    }
    return TestRaf(await File(path).open(mode: FileMode.append), this);
  }
}

Map<String, Object?> rec(int i, {FakeTime? time, String n = 'e'}) => {
      't': 'track',
      'id': uuidV4(Random(i)),
      'ts': time?.nowMs ?? 1795748400000,
      'n': n,
      'd': 'user-1',
      'i': i,
    };

/// Sealed segment file names in q/, in send order.
List<String> sealedNames(String root) {
  final names = Directory('$root/q')
      .listSync()
      .map((f) => f.uri.pathSegments.last)
      .where((n) => n.endsWith('.seg'))
      .toList();
  names.sort(
      (a, b) => compareKeys(parseSealedName(a)!.key, parseSealedName(b)!.key));
  return names;
}

List<String> openNames(String root) => Directory('$root/q')
    .listSync()
    .map((f) => f.uri.pathSegments.last)
    .where((n) => n.endsWith('.open'))
    .toList()
  ..sort();

List<String> deadNames(String root) => Directory('$root/dead')
    .listSync()
    .map((f) => f.uri.pathSegments.last)
    .toList()
  ..sort();

/// Decoded lines of one file.
List<Map<String, Object?>> fileLines(String path) {
  final data = File(path).readAsBytesSync();
  return [
    for (final (s, e) in lineRanges(data))
      jsonDecode(utf8.decode(Uint8List.sublistView(data, s, e)))
          as Map<String, Object?>,
  ];
}

/// `i` of every non-ctx record in q/ (sealed in order, then open).
List<int> queuedIndexes(String root) => [
      for (final n in [...sealedNames(root), ...openNames(root)])
        for (final l in fileLines('$root/q/$n'))
          if (l['t'] != 'ctx') l['i'] as int,
    ];

Future<Directory> tempRoot() =>
    Directory.systemTemp.createTemp('hachi_queue_test_');
