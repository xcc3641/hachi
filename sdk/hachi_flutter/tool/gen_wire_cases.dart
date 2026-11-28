// Writes test/fixtures/wire_cases.ndjson: the records of
// test/support/wire_cases.dart as hachi_flutter encodes them, followed by
// the request lines of pkg/api/testdata/batch.json (decoded and re-encoded
// by Dart). Then run the Go side to refresh the golden:
//
//   dart run tool/gen_wire_cases.dart
//   cd ../.. && go run ./sdk/hachi_flutter/tool/wire_golden/main.go
import 'dart:convert';
import 'dart:io';

import '../test/support/wire_cases.dart';

void main() {
  final out = StringBuffer();
  for (final c in wireCases()) {
    out.writeln(utf8.decode(JsonUtf8Encoder().convert(c.record)));
  }
  final sample =
      jsonDecode(File('../../pkg/api/testdata/batch.json').readAsStringSync())
          as Map<String, Object?>;
  for (final r in sample['request'] as List<Object?>) {
    out.writeln(jsonEncode(r));
  }
  File('test/fixtures/wire_cases.ndjson').writeAsStringSync(out.toString());
  stdout.writeln('wrote test/fixtures/wire_cases.ndjson');
}
