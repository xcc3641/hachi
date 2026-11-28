import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:hachi_flutter/src/queue/queue.dart';
import 'package:test/test.dart';

import '../support/fakes.dart';

void main() {
  late Directory dir;
  late String root;
  late FakeTime time;
  late TestIo io;
  final ctx = {'platform': 'ios', 'os': 'iOS', 'sdk': 'hachi_flutter/0.1.0'};

  setUp(() async {
    dir = await tempRoot();
    root = dir.path;
    time = FakeTime();
    io = TestIo();
  });

  tearDown(() async {
    if (await dir.exists()) await dir.delete(recursive: true);
  });

  Future<SegmentQueue> openQueue({
    QueueConfig config = const QueueConfig(),
    ContextProvider? context,
  }) =>
      SegmentQueue.open(
        root,
        context: context ?? () => ctx,
        config: config,
        now: time.now,
        timer: time.timer,
        random: FakeRandom(),
        openFile: io.open,
      );

  group('write', () {
    test('enqueue appends one NDJSON line per record after a ctx line',
        () async {
      final q = await openQueue();
      for (var i = 0; i < 3; i++) {
        expect(q.enqueue(rec(i)), isTrue);
      }
      await q.flushWrites();
      final open = openNames(root);
      expect(open, ['00000001.open']);
      final lines = fileLines('$root/q/${open.single}');
      expect(lines.first, {'t': 'ctx', ...ctx});
      expect(lines.skip(1).map((l) => l['i']), [0, 1, 2]);
      final raw = File('$root/q/${open.single}').readAsStringSync();
      expect(raw.endsWith('\n'), isTrue);
      expect('\n'.allMatches(raw).length, 4);
      await q.close();
    });

    test('enqueue is synchronous and does no I/O', () async {
      final q = await openQueue();
      q.enqueue(rec(0));
      expect(io.opens, 0);
      expect(io.writes, 0);
      expect(openNames(root), isEmpty);
      await q.flushWrites();
      expect(io.writes, 1);
      await q.close();
    });

    test('records of one event-loop turn are coalesced into one write',
        () async {
      final q = await openQueue();
      for (var i = 0; i < 30; i++) {
        q.enqueue(rec(i));
      }
      await q.flushWrites();
      expect(io.writes, 1);
      // Next turn: another single write.
      for (var i = 30; i < 40; i++) {
        q.enqueue(rec(i));
      }
      await q.flushWrites();
      expect(io.writes, 2);
      expect(queuedIndexes(root), List.generate(40, (i) => i));
      await q.close();
    });

    test('a turn crossing the 50-record boundary is cut into segments',
        () async {
      final q = await openQueue();
      for (var i = 0; i < 120; i++) {
        q.enqueue(rec(i));
      }
      await q.flushWrites();
      final sealed = sealedNames(root);
      expect(sealed, hasLength(2));
      expect(sealed[0], startsWith('00000001-'));
      expect(sealed[1], startsWith('00000002-'));
      for (final n in sealed) {
        final lines = fileLines('$root/q/$n');
        expect(lines.first['t'], 'ctx');
        expect(lines.length, 51);
      }
      expect(openNames(root), ['00000003.open']);
      expect(q.openRecords, 20);
      expect(queuedIndexes(root), List.generate(120, (i) => i));
      await q.close();
    });

    test('seals at 64KB', () async {
      final q = await openQueue();
      final big = 'x' * 9000;
      for (var i = 0; i < 8; i++) {
        q.enqueue({
          ...rec(i),
          'p': {'big': big}
        });
      }
      await q.flushWrites();
      final sealed = sealedNames(root);
      expect(sealed, hasLength(1));
      final size = File('$root/q/${sealed.single}').lengthSync();
      expect(size, greaterThanOrEqualTo(64 << 10));
      expect(fileLines('$root/q/${sealed.single}').length, 1 + 8);
      await q.close();
    });

    test('seals 10 seconds after the first write', () async {
      final q = await openQueue();
      var sealedCalls = 0;
      q.onSealed = () => sealedCalls++;
      q.enqueue(rec(0));
      await q.flushWrites();
      time.elapse(const Duration(seconds: 5));
      q.enqueue(rec(1));
      await q.flushWrites();
      expect(sealedNames(root), isEmpty);
      time.elapse(const Duration(seconds: 5));
      await q.flushWrites();
      expect(sealedNames(root), hasLength(1));
      expect(openNames(root), isEmpty);
      expect(sealedCalls, 1);
      expect(queuedIndexes(root), [0, 1]);
      await q.close();
    });

    test('seal() seals the open segment; nothing to seal is a no-op', () async {
      final q = await openQueue();
      await q.seal();
      expect(sealedNames(root), isEmpty);
      q.enqueue(rec(0));
      await q.seal(); // includes the record enqueued in this same turn
      expect(sealedNames(root), hasLength(1));
      expect(openNames(root), isEmpty);
      await q.close();
    });

    test('every segment starts with the ctx current at its first write',
        () async {
      var version = '1.0';
      final q = await openQueue(context: () => {'app_version': version});
      q.enqueue(rec(0));
      await q.seal();
      version = '2.0';
      q.enqueue(rec(1));
      await q.seal();
      final sealed = sealedNames(root);
      expect(fileLines('$root/q/${sealed[0]}').first,
          {'t': 'ctx', 'app_version': '1.0'});
      expect(fileLines('$root/q/${sealed[1]}').first,
          {'t': 'ctx', 'app_version': '2.0'});
      await q.close();
    });

    test('batch id is in the file name and survives a restart', () async {
      var q = await openQueue();
      q.enqueue(rec(0));
      await q.seal();
      final first = await q.peekOldest();
      expect(isUuid(first!.batchId), isTrue);
      expect(first.name, '00000001-${first.batchId}.seg');
      await q.close();
      q = await openQueue();
      final again = await q.peekOldest();
      expect(again!.batchId, first.batchId);
      await q.close();
    });

    test('enqueue and seal interleaved keep the order', () async {
      final q = await openQueue();
      final futures = <Future<void>>[];
      for (var i = 0; i < 200; i++) {
        q.enqueue(rec(i));
        if (i % 7 == 0) futures.add(q.seal());
        if (i % 13 == 0) await Future<void>.delayed(Duration.zero);
      }
      await Future.wait(futures);
      await q.close();
      expect(queuedIndexes(root), List.generate(200, (i) => i));
      for (final n in sealedNames(root)) {
        expect(fileLines('$root/q/$n').first['t'], 'ctx');
      }
    });

    test('close() leaves every record on disk', () async {
      var q = await openQueue();
      for (var i = 0; i < 75; i++) {
        q.enqueue(rec(i));
      }
      await q.close();
      expect(q.enqueue(rec(99)), isFalse);
      expect(queuedIndexes(root), List.generate(75, (i) => i));
      q = await openQueue();
      expect(q.sealedCount, 2); // the .open was sealed on start-up
      await q.close();
      expect(queuedIndexes(root), List.generate(75, (i) => i));
    });

    test('a record over 64KB is dropped and counted too_large', () async {
      final q = await openQueue();
      expect(
          q.enqueue({
            ...rec(0),
            'p': {'s': 'x' * (64 << 10)}
          }),
          isFalse);
      expect(q.enqueue(rec(1)), isTrue);
      await q.close();
      expect(q.state.dropped, {DropReason.tooLarge: 1});
      expect(queuedIndexes(root), [1]);
    });

    test('an unencodable record is dropped and counted encode_error', () async {
      final q = await openQueue();
      expect(
          q.enqueue({
            ...rec(0),
            'p': {'x': double.nan}
          }),
          isFalse);
      expect(
          q.enqueue({
            ...rec(1),
            'p': {'x': Object()}
          }),
          isFalse);
      await q.close();
      expect(q.state.dropped, {DropReason.encodeError: 2});
    });

    test('a torn write is truncated and retried; nothing glues together',
        () async {
      final q = await openQueue();
      q.enqueue(rec(0));
      await q.flushWrites();
      io
        ..failWrites = 1
        ..tornWrite = true;
      q.enqueue(rec(1));
      q.enqueue(rec(2));
      await q.flushWrites();
      expect(q.bufferedBytes, greaterThan(0));
      time.elapse(const Duration(seconds: 1)); // write retry timer
      await q.flushWrites();
      expect(q.bufferedBytes, 0);
      expect(queuedIndexes(root), [0, 1, 2]);
      await q.close();
    });

    test('write chain backed up over the buffer cap drops oldest, counted',
        () async {
      final q = await openQueue(
        config: const QueueConfig(maxBufferedBytes: 2000),
      );
      io.failOpens = 1000;
      for (var i = 0; i < 50; i++) {
        q.enqueue(rec(i));
        await Future<void>.delayed(Duration.zero);
      }
      expect(q.bufferedBytes, lessThanOrEqualTo(2000));
      final dropped = q.state.dropped[DropReason.bufferOverflow]!;
      expect(dropped, greaterThan(0));
      io.failOpens = 0;
      time.elapse(const Duration(seconds: 1));
      await q.close();
      final kept = queuedIndexes(root);
      expect(kept.length + dropped, 50);
      expect(kept, List.generate(kept.length, (i) => 50 - kept.length + i));
    });
    test('close() with writes still failing counts what is lost', () async {
      final q = await openQueue();
      io.failOpens = 1000;
      for (var i = 0; i < 3; i++) {
        q.enqueue(rec(i));
      }
      await q.close();
      expect(q.state.dropped, {DropReason.bufferOverflow: 3});
      expect(q.bufferedBytes, 0);
    });
  });

  group('recovery', () {
    test('.open with a torn last line: tail cut, counted, sealed', () async {
      var q = await openQueue();
      for (var i = 0; i < 3; i++) {
        q.enqueue(rec(i));
      }
      await q.close();
      File('$root/q/00000001.open')
          .writeAsStringSync('{"t":"track","id":"x', mode: FileMode.append);
      q = await openQueue();
      expect(openNames(root), isEmpty);
      expect(sealedNames(root), hasLength(1));
      expect(queuedIndexes(root), [0, 1, 2]);
      expect(q.state.dropped, {DropReason.corruptLine: 1});
      await q.close();
    });

    test('empty .open is deleted', () async {
      Directory('$root/q').createSync(recursive: true);
      File('$root/q/00000007.open').writeAsBytesSync(const []);
      final q = await openQueue();
      expect(openNames(root), isEmpty);
      expect(sealedNames(root), isEmpty);
      q.enqueue(rec(0));
      await q.flushWrites();
      expect(openNames(root), ['00000008.open']); // numbering continues
      await q.close();
    });

    test('.open with only a ctx line and a torn record is deleted', () async {
      Directory('$root/q').createSync(recursive: true);
      File('$root/q/00000003.open')
          .writeAsStringSync('{"t":"ctx","os":"iOS"}\n{"t":"tra');
      final q = await openQueue();
      expect(openNames(root), isEmpty);
      expect(sealedNames(root), isEmpty);
      expect(q.state.dropped, {DropReason.corruptLine: 1});
      await q.close();
    });

    test('only .seg files: kept in order, numbering continues', () async {
      var q = await openQueue();
      for (var i = 0; i < 3; i++) {
        q.enqueue(rec(i));
        await q.seal();
      }
      await q.close();
      final before = sealedNames(root);
      q = await openQueue();
      expect(sealedNames(root), before);
      q.enqueue(rec(3));
      await q.seal();
      expect(sealedNames(root).last, startsWith('00000004-'));
      expect(queuedIndexes(root), [0, 1, 2, 3]);
      expect(q.state.dropped, isEmpty);
      await q.close();
    });

    test('leftover .tmp files are deleted; unknown files are ignored',
        () async {
      Directory('$root/q').createSync(recursive: true);
      File('$root/q/00000001.0-${uuidV4(FakeRandom())}.seg.tmp')
          .writeAsStringSync('x');
      File('$root/q/notes.txt').writeAsStringSync('x');
      final q = await openQueue();
      expect(File('$root/q/notes.txt').existsSync(), isTrue);
      expect(
          Directory('$root/q').listSync().where((f) => f.path.endsWith('.tmp')),
          isEmpty);
      expect(q.sealedCount, 0);
      await q.close();
    });

    test('a bad line in the middle is kept; other lines are untouched',
        () async {
      var q = await openQueue();
      q.enqueue(rec(0));
      await q.close();
      File('$root/q/00000001.open')
          .writeAsStringSync('not json at all\n', mode: FileMode.append);
      q = await openQueue();
      q.enqueue(rec(1));
      await q.close();
      final seg = sealedNames(root).single;
      final raw = File('$root/q/$seg').readAsStringSync().split('\n');
      expect(raw[2], 'not json at all');
      expect(jsonDecode(raw[1])['i'], 0);
      expect(q.state.dropped, isEmpty); // no line-by-line validation
    });

    test('killed process: awaited records survive in order, tail may be lost',
        () async {
      final q1 = await openQueue();
      for (var i = 0; i < 137; i++) {
        q1.enqueue(rec(i));
        if (i % 10 == 9) await q1.flushWrites();
      }
      await q1.flushWrites(); // 0..136 are on disk
      for (var i = 137; i < 150; i++) {
        q1.enqueue(rec(i)); // never awaited
      }
      q1.debugAbandon(); // process dies before the microtask writes
      // A torn write that reached the page cache.
      final open = openNames(root).single;
      File('$root/q/$open')
          .writeAsStringSync('{"t":"track","i":13', mode: FileMode.append);

      final q2 = await openQueue();
      final got = queuedIndexes(root);
      expect(got.length, greaterThanOrEqualTo(137));
      expect(got, List.generate(got.length, (i) => i));
      expect(openNames(root), isEmpty);
      expect(q2.state.dropped[DropReason.corruptLine], 1);
      q2.enqueue(rec(1000));
      await q2.close();
      expect(queuedIndexes(root).last, 1000);
    });
  });

  group('state.json', () {
    test('written only when the content changes, via tmp + rename', () async {
      final q = await openQueue();
      final s = q.state;
      s.set('distinct_id', 'a');
      await s.flush();
      expect(s.writes, 1);
      s.set('distinct_id', 'a');
      await s.flush();
      expect(s.writes, 1);
      s.setAll({'session': 's1', 'opt_out': false});
      await s.flush();
      expect(s.writes, 2);
      expect(File('$root/state.json.tmp').existsSync(), isFalse);
      expect(jsonDecode(File('$root/state.json').readAsStringSync()),
          {'distinct_id': 'a', 'session': 's1', 'opt_out': false});
      await q.close();
      final again = await StateStore.open('$root/state.json');
      expect(again['session'], 's1');
      expect(again.wasReset, isFalse);
    });

    test('corrupt state.json is rebuilt and counted state_reset', () async {
      File('$root/state.json').writeAsStringSync('{"distinct_id": "a",');
      final q = await openQueue();
      expect(q.state.wasReset, isTrue);
      expect(q.state['distinct_id'], isNull);
      expect(q.state.dropped, {DropReason.stateReset: 1});
      await q.close();
      final again = await StateStore.open('$root/state.json');
      expect(again.wasReset, isFalse);
      expect(again.dropped, {DropReason.stateReset: 1});
    });

    test('state.json that is not an object is rebuilt', () async {
      File('$root/state.json').writeAsStringSync('[1,2]');
      final s = await StateStore.open('$root/state.json');
      expect(s.wasReset, isTrue);
      expect(s.dropped, {DropReason.stateReset: 1});
      await s.flush(); // the reset is written; finish before tearDown
    });
  });

  group('limits', () {
    test('over the size cap: oldest segments deleted, counted over_capacity',
        () async {
      final q = await openQueue(
        config: const QueueConfig(maxTotalBytes: 1500),
      );
      for (var i = 0; i < 10; i++) {
        q.enqueue(rec(i));
        q.enqueue(rec(100 + i));
        await q.seal();
      }
      expect(q.totalBytes, lessThanOrEqualTo(1500));
      final kept = queuedIndexes(root);
      final dropped = q.state.dropped[DropReason.overCapacity]!;
      expect(kept.length + dropped, 20);
      // Newest survive, in order.
      expect(kept.last, 109);
      await q.close();
    });

    test('older than 14 days: deleted and counted expired', () async {
      final q = await openQueue();
      q.enqueue(rec(0));
      q.enqueue(rec(1));
      await q.seal();
      time.elapse(const Duration(days: 10));
      q.enqueue(rec(2));
      await q.seal();
      time.elapse(const Duration(days: 5));
      final s = await q.peekOldest();
      expect(s!.records, 1);
      expect(fileLines(s.path).last['i'], 2);
      expect(q.state.dropped, {DropReason.expired: 2});
      await q.close();
    });

    test('expired segments are dropped on start-up (file mtime)', () async {
      var q = await openQueue();
      q.enqueue(rec(0));
      await q.seal();
      await q.close();
      time.nowMs = DateTime.now().millisecondsSinceEpoch +
          const Duration(days: 15).inMilliseconds;
      q = await openQueue();
      expect(q.sealedCount, 0);
      expect(q.state.dropped, {DropReason.expired: 1});
      await q.close();
    });

    test('dead/ over its cap: oldest deleted, counted dead_letter', () async {
      final q = await openQueue(
        config: const QueueConfig(maxDeadSegments: 3),
      );
      for (var i = 0; i < 5; i++) {
        q.enqueue(rec(i));
        await q.seal();
        final s = await q.peekOldest();
        time.elapse(const Duration(seconds: 1));
        await q.moveToDead(s!, reason: DropReason.badBatch);
      }
      expect(q.deadCount, 3);
      expect(deadNames(root), hasLength(3));
      expect(
          q.state.dropped, {DropReason.badBatch: 5, DropReason.deadLetter: 2});
      final deadI = [
        for (final n in deadNames(root))
          fileLines('$root/dead/$n').last['i'] as int
      ]..sort();
      expect(deadI, [2, 3, 4]);
      await q.close();
    });
  });

  group('sender interface', () {
    test('peekOldest returns the oldest sealed segment with counts', () async {
      final q = await openQueue();
      expect(await q.peekOldest(), isNull);
      for (var i = 0; i < 3; i++) {
        q.enqueue(rec(i));
      }
      await q.seal();
      q.enqueue(rec(3));
      await q.seal();
      q.enqueue(rec(4)); // open, not offered
      final s = await q.peekOldest();
      expect(s!.lines, 4);
      expect(s.records, 3);
      expect(s.bytes, File(s.path).lengthSync());
      expect(utf8.decode(s.data), File(s.path).readAsStringSync());
      await q.close();
    });

    test('remove deletes; removing twice is a no-op', () async {
      final q = await openQueue();
      q.enqueue(rec(0));
      await q.seal();
      q.enqueue(rec(1));
      await q.seal();
      final s = (await q.peekOldest())!;
      await q.remove(s);
      await q.remove(s);
      expect(File(s.path).existsSync(), isFalse);
      expect(fileLines((await q.peekOldest())!.path).last['i'], 1);
      await q.close();
    });

    test('moveToDead moves the file and counts its records', () async {
      final q = await openQueue();
      q.enqueue(rec(0));
      q.enqueue(rec(1));
      await q.seal();
      final s = (await q.peekOldest())!;
      await q.moveToDead(s, reason: DropReason.badBatch);
      expect(await q.peekOldest(), isNull);
      expect(deadNames(root), [s.name]);
      expect(q.state.dropped, {DropReason.badBatch: 2});
      await q.close();
    });

    test('split: two halves with ctx and new ids, in the same place', () async {
      final q = await openQueue();
      for (var i = 0; i < 5; i++) {
        q.enqueue(rec(i));
      }
      await q.seal();
      q.enqueue(rec(5));
      await q.seal();
      final s = (await q.peekOldest())!;
      expect(await q.split(s), isTrue);
      final names = sealedNames(root);
      expect(names, hasLength(3));
      expect(names[0], startsWith('00000001.0-'));
      expect(names[1], startsWith('00000001.1-'));
      expect(names[2], startsWith('00000002-'));
      final a = fileLines('$root/q/${names[0]}');
      final b = fileLines('$root/q/${names[1]}');
      expect(a.first['t'], 'ctx');
      expect(b.first['t'], 'ctx');
      expect(a.skip(1).map((l) => l['i']), [0, 1, 2]);
      expect(b.skip(1).map((l) => l['i']), [3, 4]);
      final ids = {
        s.batchId,
        parseSealedName(names[0])!.batchId,
        parseSealedName(names[1])!.batchId,
      };
      expect(ids, hasLength(3));
      expect(File(s.path).existsSync(), isFalse);
      // Halves keep the parent's age.
      expect((await q.peekOldest())!.modifiedMs, s.modifiedMs);
      // Split again: order still holds across restarts.
      final first = (await q.peekOldest())!;
      expect(await q.split(first), isTrue);
      await q.close();
      final q2 = await openQueue();
      expect(queuedIndexes(root), [0, 1, 2, 3, 4, 5]);
      await q2.close();
    });

    test('split of a one-record segment returns false and changes nothing',
        () async {
      final q = await openQueue();
      q.enqueue(rec(0));
      await q.seal();
      final s = (await q.peekOldest())!;
      expect(await q.split(s), isFalse);
      expect(sealedNames(root), [s.name]);
      await q.close();
    });

    test('clear() removes everything and the counters; later records stay',
        () async {
      final q = await openQueue();
      q.state.addDropped(DropReason.expired, 3);
      for (var i = 0; i < 60; i++) {
        q.enqueue(rec(i));
      }
      await q.flushWrites();
      final s = (await q.peekOldest())!;
      await q.moveToDead(s, reason: DropReason.badBatch);
      q.enqueue(rec(60)); // still in memory: cleared too
      final cleared = q.clear();
      q.enqueue(rec(61));
      await cleared;
      await q.close();
      expect(deadNames(root), isEmpty);
      expect(queuedIndexes(root), [61]);
      expect(q.state.dropped, isEmpty);
      expect(q.state.pendingStats, isNull);
    });
  });

  group('sdk_stats counters', () {
    test('counts move to a pending record that is reused until acked',
        () async {
      final q = await openQueue();
      final s = q.state;
      var n = 0;
      String id() => 'id-${n++}';
      expect(s.takeStatsRecord(nowMs: 1, newId: id), isNull);
      s.addDropped(DropReason.expired, 2);
      s.addDropped(DropReason.overCapacity);
      final r1 = s.takeStatsRecord(nowMs: 5, newId: id)!;
      expect(r1, {
        't': 'sdk_stats',
        'id': 'id-0',
        'ts': 5,
        'dropped': {'expired': 2, 'over_capacity': 1},
      });
      // New drops while in flight do not change the pending record.
      s.addDropped(DropReason.expired);
      final r2 = s.takeStatsRecord(nowMs: 9, newId: id)!;
      expect(r2, r1); // send failed, retried: same id, same counts
      s.ackStats('id-0');
      final r3 = s.takeStatsRecord(nowMs: 10, newId: id)!;
      expect(r3['id'], 'id-1');
      expect(r3['dropped'], {'expired': 1});
      s.ackStats('id-1');
      expect(s.takeStatsRecord(nowMs: 11, newId: id), isNull);
      await q.close();
      // Pending state is persisted.
      final again = await StateStore.open('$root/state.json');
      expect(again.pendingStats, isNull);
      expect(again.dropped, isEmpty);
    });

    test('pending record survives a restart', () async {
      final q = await openQueue();
      q.state.addDropped(DropReason.expired, 4);
      q.state.takeStatsRecord(nowMs: 5, newId: () => 'abc');
      await q.close();
      final again = await StateStore.open('$root/state.json');
      expect(
          again.takeStatsRecord(nowMs: 99, newId: () => 'zzz')!['id'], 'abc');
      await again.flush();
    });
  });
}
