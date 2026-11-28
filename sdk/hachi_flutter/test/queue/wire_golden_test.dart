// Dart encoding vs the Go server's rules. The golden comes from
// tool/wire_golden/main.go (api.ValidateLine + api.PropsSize) run on
// test/fixtures/wire_cases.ndjson; regenerate both with the commands in
// tool/gen_wire_cases.dart.
import 'dart:convert';
import 'dart:io';

import 'package:hachi_flutter/src/queue/queue.dart';
import 'package:test/test.dart';

import '../support/wire_cases.dart';

void main() {
  final lines = File('test/fixtures/wire_cases.ndjson')
      .readAsStringSync()
      .split('\n')
      .where((l) => l.isNotEmpty)
      .toList();
  final golden =
      (jsonDecode(File('test/fixtures/wire_golden.json').readAsStringSync())
              as List<Object?>)
          .cast<Map<String, Object?>>();
  final cases = wireCases();

  test('fixture and golden are in sync with wire_cases.dart', () {
    expect(golden, hasLength(lines.length));
    expect(lines.length, greaterThan(cases.length));
    for (var i = 0; i < cases.length; i++) {
      expect(utf8.decode(JsonUtf8Encoder().convert(cases[i].record)), lines[i],
          reason:
              'case "${cases[i].name}" changed: rerun tool/gen_wire_cases.dart');
    }
  });

  for (var i = 0; i < cases.length; i++) {
    final c = cases[i];
    test('case "${c.name}": Go verdict and PropsSize match Dart', () {
      final g = golden[i];
      final p = c.record['p'];
      expect(propsSize(p as Map<String, Object?>?), g['props_size']);
      expect(utf8.encode(lines[i]).length, g['line_bytes']);
      expect(utf8.encode(lines[i]).length, lessThanOrEqualTo(maxLineBytes));
      if (c.reason == null) {
        expect(g['accepted'], isTrue, reason: '${g['reason']}');
      } else {
        expect(g['accepted'], isFalse);
        expect(g['reason'], c.reason);
      }
    });
  }

  test('pkg/api/testdata batch sample: PropsSize matches on every line', () {
    for (var i = cases.length; i < lines.length; i++) {
      final r = jsonDecode(lines[i]) as Map<String, Object?>;
      expect(
          propsSize(r['p'] as Map<String, Object?>?), golden[i]['props_size'],
          reason: 'line ${i + 1}');
    }
    final verdicts = golden.sublist(cases.length);
    expect(verdicts.where((g) => g['accepted'] == true), hasLength(7));
    expect(verdicts.last['reason'], 'bad_id');
  });

  test('name length counts code points like the server', () {
    expect(nameRunes('😀' * 64 + 'n' * 64), maxNameRunes);
    expect(nameRunes('é'), 1);
  });
}
