import 'dart:convert';

import 'package:hachi_flutter/hachi_core.dart';
import 'package:hachi_flutter/src/queue/limits.dart';
import 'package:test/test.dart';

import 'harness.dart';

class _Thing {
  @override
  String toString() => 'thing!';
}

class _Bad {
  @override
  String toString() => throw StateError('no');
}

void main() {
  group('cleanProps', () {
    test('every value type', () {
      final counts = <String, int>{};
      final out = cleanProps({
        's': 'x',
        'i': 42,
        'big': 9007199254740993,
        'd': 1.5,
        'neg0': -0.0,
        'b': false,
        'dt': DateTime.utc(2026, 11, 27, 9, 30, 0, 123),
        'local': DateTime.fromMillisecondsSinceEpoch(1795748400000),
        'list': [1, 'a', null, true, [2.5], {'k': 'v', 'n': null}],
        'map': {
          'nested': {'deep': [DateTime.utc(2026)]},
          'gone': null,
        },
        'set': {1, 2},
        'null': null,
        'nan': double.nan,
        'inf': double.infinity,
        'listNan': [1, double.negativeInfinity, 2],
        'obj': _Thing(),
        'bad': _Bad(),
        'keys': {1: 'one', 'two': 2},
      }, counts);
      expect(out, {
        's': 'x',
        'i': 42,
        'big': 9007199254740993,
        'd': 1.5,
        'neg0': -0.0,
        'b': false,
        'dt': '2026-11-27T09:30:00.123Z',
        'local': DateTime.fromMillisecondsSinceEpoch(1795748400000, isUtc: true)
            .toIso8601String(),
        'list': [1, 'a', null, true, [2.5], {'k': 'v'}],
        'map': {
          'nested': {
            'deep': ['2026-01-01T00:00:00.000Z']
          },
        },
        'set': [1, 2],
        'listNan': [1, 2],
        'obj': 'thing!',
        'keys': {'1': 'one', 'two': 2},
      });
      expect(out.keys.toList(), [
        's', 'i', 'big', 'd', 'neg0', 'b', 'dt', 'local', 'list', 'map', //
        'set', 'listNan', 'obj', 'keys',
      ]);
      expect(counts, {'non_finite_value': 3, 'coerced_value': 2});
      expect(() => jsonEncode(out), returnsNormally);
    });

    test('nesting deeper than the cap becomes a string', () {
      Object v = 'leaf';
      for (var i = 0; i < 40; i++) {
        v = [v];
      }
      final counts = <String, int>{};
      final out = cleanProps({'deep': v}, counts);
      expect(counts, {'coerced_value': 1});
      expect(() => jsonEncode(out), returnsNormally);
    });
  });

  group('limitProps', () {
    test('within limits: unchanged', () {
      final p = {for (var i = 0; i < 255; i++) 'k$i': i};
      final (out, cut) = limitProps(p);
      expect(cut, isFalse);
      expect(identical(out, p), isTrue);
    });

    test('over 255 keys: the first 255 are kept', () {
      final (out, cut) = limitProps({for (var i = 0; i < 300; i++) 'k$i': i});
      expect(cut, isTrue);
      expect(out.keys, [for (var i = 0; i < 255; i++) 'k$i']);
    });

    for (final (label, value) in [
      ('ascii', 'x' * 1000),
      ('U+2028 (Go escapes it)', ' ' * 300),
      ('emoji', '😀' * 250),
    ]) {
      test('over 32 KB ($label): dropped from the end, the most that fits',
          () {
        final p = {for (var i = 0; i < 60; i++) 'k$i': value};
        expect(propsSize(p), greaterThan(maxPropsBytes));
        final (out, cut) = limitProps(p);
        expect(cut, isTrue);
        expect(propsSize(out), lessThanOrEqualTo(maxPropsBytes));
        final n = out.length;
        expect(out.keys, [for (var i = 0; i < n; i++) 'k$i']);
        expect(propsSize({...out, 'k$n': value}), greaterThan(maxPropsBytes));
      });
    }

    test('one value over 32 KB on its own: dropped', () {
      final (out, cut) = limitProps({'a': 1, 'huge': 'x' * 40000});
      expect(cut, isTrue);
      expect(out, {'a': 1});
    });

    test('both limits at once', () {
      final (out, _) =
          limitProps({for (var i = 0; i < 400; i++) 'k$i': 'v' * 200});
      expect(out.length, lessThanOrEqualTo(maxProps));
      expect(propsSize(out), lessThanOrEqualTo(maxPropsBytes));
    });
  });

  group('through track (server limits)', () {
    late Harness h;
    setUp(() async => h = await Harness.start());
    tearDown(() => h.dispose());

    test('name, count and size truncated; counted once per record', () async {
      final c = await h.open();
      final longName = '名' * 100 + '😀' * 100; // 200 code points
      c.track(longName);
      c.track('many', {for (var i = 0; i < 300; i++) 'k$i': i});
      c.track('big', {for (var i = 0; i < 50; i++) 'k$i': 'x' * 1000});
      c.people.set({for (var i = 0; i < 300; i++) 'k$i': i});
      c.track('fine', {'a': null, 'b': 1});
      await c.flush();
      final r = h.server.records;
      final n0 = r[0]['n']! as String;
      expect(n0.runes.length, maxNameRunes);
      expect(longName.startsWith(n0), isTrue);
      expect((r[1]['p']! as Map), hasLength(maxProps));
      expect(propsSize(r[2]['p']! as Map<String, Object?>),
          lessThanOrEqualTo(maxPropsBytes));
      expect((r[3]['p']! as Map), hasLength(maxProps));
      expect(r[4]['p'], {'b': 1});
      final stats = h.server.lines.singleWhere((l) => l['t'] == 'sdk_stats');
      expect(stats['dropped'], {'truncated': 4});
    });

    test('people with nothing left after cleaning queue nothing', () async {
      final c = await h.open();
      c.people.set({'a': null});
      c.people.setOnce({});
      c.people.unset([]);
      c.track('e');
      await c.flush();
      expect(h.server.records.map((l) => l['t']), ['track']);
    });
  });
}
