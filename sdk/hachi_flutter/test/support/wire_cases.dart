import 'dart:math';

import 'package:hachi_flutter/src/queue/queue.dart';

/// `ts` of every case and the `-now` the Go golden program validates with.
const wireNowMs = 1795748400000;

class WireCase {
  const WireCase(this.name, this.record, {this.reason});
  final String name;
  final Map<String, Object?> record;

  /// Expected server verdict: null = accepted, otherwise the reject reason.
  final String? reason;
}

String _id(int i) => uuidV4(Random(1000 + i));

Map<String, Object?> _track(int i, Map<String, Object?> p, {String? n}) => {
      't': 'track',
      'id': _id(i),
      'ts': wireNowMs,
      'n': n ?? 'case_$i',
      'd': 'user-1',
      's': _id(500 + i),
      'p': p,
    };

/// Pads `p['pad']` so that propsSize(p) == [size] by Dart's computation.
Map<String, Object?> _sized(Map<String, Object?> base, int size) {
  final p = {...base, 'pad': ''};
  final missing = size - propsSize(p);
  p['pad'] = 'x' * missing;
  assert(propsSize(p) == size);
  return p;
}

/// Records as hachi_flutter encodes them, with the verdict we expect from
/// `api.ValidateLine`. test/fixtures/wire_cases.ndjson is generated from
/// this list (tool/gen_wire_cases.dart) and
/// test/fixtures/wire_golden.json from that file by the Go program
/// (tool/wire_golden/main.go).
List<WireCase> wireCases() {
  var i = 0;
  return [
    const WireCase('ctx', {
      't': 'ctx',
      'platform': 'ios',
      'os': 'iOS',
      'os_version': '18.1',
      'app_version': '1.5.1',
      'build': '27',
      'device_model': 'iPhone16,2',
      'locale': 'ja_JP',
      'tz_offset': 540,
      'sdk': 'hachi_flutter/0.1.0',
      'env': 'production',
    }),
    WireCase(
        'all value types',
        _track(i++, {
          'str': 'hello',
          'int': 1200,
          'neg': -7,
          'big': 9223372036854775807,
          'dbl': 1.5,
          'one': 1.0,
          'exp': 1e21,
          'negzero': -0.0,
          'bool': true,
          'list': [1, 'a', null, false, 2.5],
          'map': {
            'nested': {'deep': 'x'},
            'arr': []
          },
          'emptymap': <String, Object?>{},
        })),
    WireCase(
        'unicode values and keys',
        _track(i++, {
          '日本語': 'こんにちは',
          'emoji': '😀🇯🇵👨‍👩‍👧',
          'é': 'ü',
        })),
    WireCase(
        'escapes in keys and values',
        _track(i++, {
          'quote"key': 'quote"value',
          'back\\slash': 'back\\slash',
          'slash/': '/',
          'html<>&': '<>&',
          'ctl\u0001\b\f\n\r\t': '\u0001\b\f\n\r\t\u001f',
          'del\u007f': '\u007f',
        })),
    WireCase(
        'line separators',
        _track(i++, {
          'ls\u2028key': 'ls\u2028value',
          'ps\u2029': '\u2029',
        })),
    WireCase(
        'lone surrogates',
        _track(i++, {
          'lone\ud800': 'value\udc00',
          '\udc00tail': 1,
        })),
    WireCase('name 128 runes with emoji',
        _track(i++, {'a': 1}, n: '😀' * 64 + 'n' * 64)),
    WireCase('name 129 runes', _track(i++, {'a': 1}, n: '😀' * 129),
        reason: 'name_too_long'),
    WireCase(
        '255 props', _track(i++, {for (var k = 0; k < 255; k++) 'k$k': k})),
    WireCase('256 props', _track(i++, {for (var k = 0; k < 256; k++) 'k$k': k}),
        reason: 'too_many_props'),
    WireCase('props exactly 32768 bytes',
        _track(i++, _sized({'a': 'b', '😀': '日本'}, maxPropsBytes))),
    WireCase(
        'props 32769 bytes', _track(i++, _sized({'a': 'b'}, maxPropsBytes + 1)),
        reason: 'too_large'),
    WireCase('props 32768 with a U+2028 key',
        _track(i++, _sized({'k\u2028': 'v', 'x\u2029y': 2}, maxPropsBytes))),
    WireCase('props 32769 with a U+2028 key',
        _track(i++, _sized({'k\u2028': 'v'}, maxPropsBytes + 1)),
        reason: 'too_large'),
    WireCase(
        'props 32768 with U+2028 in nested values',
        _track(
            i++,
            _sized({
              'n': {
                'k\u2028': ['\u2029', 'a\u2028b']
              },
              'v': 'lone\ud800',
            }, maxPropsBytes))),
    WireCase('props 32769 with U+2028 in a value',
        _track(i++, _sized({'v': '\u2028\u2029'}, maxPropsBytes + 1)),
        reason: 'too_large'),
    WireCase('props 32768 with a lone-surrogate key',
        _track(i++, _sized({'k\ud800': 'v'}, maxPropsBytes))),
    WireCase('track without props', {
      't': 'track',
      'id': _id(i++),
      'ts': wireNowMs,
      'n': 'app_open',
      'd': 'user-1',
    }),
    WireCase('identify', {
      't': 'identify',
      'id': _id(i++),
      'ts': wireNowMs,
      'd': 'real-id',
      'a': 'anon-id',
    }),
    WireCase('people_set', {
      't': 'people_set',
      'id': _id(i++),
      'ts': wireNowMs,
      'd': 'real-id',
      'p': {'locale': 'ja', 'vip': true},
    }),
    WireCase('people_set_once', {
      't': 'people_set_once',
      'id': _id(i++),
      'ts': wireNowMs,
      'd': 'real-id',
      'p': {'first_seen_at': wireNowMs},
    }),
    WireCase('people_unset', {
      't': 'people_unset',
      'id': _id(i++),
      'ts': wireNowMs,
      'd': 'real-id',
      'k': ['notif_channel'],
    }),
    WireCase('sdk_stats', {
      't': 'sdk_stats',
      'id': _id(i++),
      'ts': wireNowMs,
      'dropped': {'expired': 12, 'rejected_bad_id': 1},
    }),
    WireCase('upper-case uuid', {
      't': 'track',
      'id': _id(i++).toUpperCase(),
      'ts': wireNowMs,
      'n': 'x',
      'd': 'u',
    }),
  ];
}
