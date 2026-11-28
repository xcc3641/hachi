// Enqueue latency regression (docs/flutter-sdk.md section 4 "性能目标":
// < 1 ms per enqueue, independent of the backlog). Not in the default run:
//
//   dart test -P bench
@Tags(['bench'])
library;

import 'dart:async';
import 'dart:io';
import 'dart:math';

import 'package:hachi_flutter/src/queue/queue.dart';
import 'package:test/test.dart';

Map<String, Object?> _record(int i, Random r) => {
      't': 'track',
      'id': uuidV4(r),
      'ts': 1795748400000 + i,
      'n': 'export_done',
      'd': '8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11',
      's': '6d1f0c1a-0d0b-4a8e-8d43-c1f0e2a7b9d4',
      'p': {
        'duration_ms': 1200 + i,
        'vip_active': i.isEven,
        'screen': 'editor/timeline',
        'clip_count': i % 17,
        'resolution': '1920x1080',
        'codec': 'h264',
        'fps': 29.97,
        'locale': 'ja_JP',
        'first_app_version': '1.4.1',
        'tags': ['a', 'b', 'c'],
      },
    };

/// Percentile of [sorted] stopwatch ticks, in microseconds.
double _pct(List<int> sorted, double p, int freq) =>
    sorted[min(sorted.length - 1, (sorted.length * p).floor())] * 1e6 / freq;

void main() {
  const samples = 2000;
  const warmup = 500;
  final results = <String>[];

  for (final backlog in [0, 1000, 10000]) {
    test('enqueue p95 with backlog $backlog', () async {
      final dir = await Directory.systemTemp.createTemp('hachi_bench_');
      final r = Random(1);
      try {
        // Build the backlog as sealed segments (50 records each).
        final pre = await SegmentQueue.open(dir.path);
        for (var i = 0; i < backlog; i++) {
          pre.enqueue(_record(i, r));
          if (i % 500 == 499) await pre.flushWrites();
        }
        await pre.seal();
        await pre.close();

        final q = await SegmentQueue.open(dir.path);
        expect(q.sealedCount, (backlog / 50).ceil());
        final sw = Stopwatch()..start();
        final ticks = <int>[];
        final f = sw.frequency;
        for (var i = 0; i < warmup + samples; i++) {
          final rec = _record(i, r);
          final t0 = sw.elapsedTicks;
          q.enqueue(rec);
          final dt = sw.elapsedTicks - t0;
          if (i >= warmup) ticks.add(dt);
          // Sparse: yield like taps and page views do.
          await Future<void>.delayed(Duration.zero);
        }
        await q.close();
        ticks.sort();
        final line = 'backlog ${backlog.toString().padLeft(5)}: '
            'p50 ${_pct(ticks, .50, f).toStringAsFixed(1)} µs  '
            'p95 ${_pct(ticks, .95, f).toStringAsFixed(1)} µs  '
            'p99 ${_pct(ticks, .99, f).toStringAsFixed(1)} µs  '
            'max ${_pct(ticks, 1, f).toStringAsFixed(1)} µs';
        results.add(line);
        print(line);
        expect(_pct(ticks, .95, f), lessThan(1000), reason: 'p95 over 1 ms');
      } finally {
        await dir.delete(recursive: true);
      }
    });
  }

  tearDownAll(() {
    if (results.isNotEmpty) print('\n${results.join('\n')}');
  });
}
