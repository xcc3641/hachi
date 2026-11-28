import 'dart:async';
import 'dart:math';

/// Wall clock in Unix milliseconds. Injected so tests never sleep.
typedef NowMs = int Function();

/// Creates a one-shot timer. Injected so tests can drive time by hand.
typedef TimerFactory = Timer Function(Duration delay, void Function() callback);

int systemNowMs() => DateTime.now().millisecondsSinceEpoch;

Timer systemTimer(Duration delay, void Function() callback) =>
    Timer(delay, callback);

const _hex = '0123456789abcdef';

/// A random (version 4) UUID in lower-case 8-4-4-4-12 form.
String uuidV4(Random random) {
  final sb = StringBuffer();
  for (var i = 0; i < 16; i++) {
    var b = random.nextInt(256);
    if (i == 6) b = (b & 0x0f) | 0x40;
    if (i == 8) b = (b & 0x3f) | 0x80;
    if (i == 4 || i == 6 || i == 8 || i == 10) sb.write('-');
    sb
      ..write(_hex[b >> 4])
      ..write(_hex[b & 0x0f]);
  }
  return sb.toString();
}

final _uuidPattern = RegExp(
  r'^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$',
);

/// Same check as `api.IsUUID`.
bool isUuid(String s) => _uuidPattern.hasMatch(s);
