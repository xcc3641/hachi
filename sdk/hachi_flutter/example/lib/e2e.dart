// Script mode for tool/e2e_device.sh (built with --dart-define=HACHI_E2E=true).
//
// Every second the app looks for `<application support>/hachi_e2e_cmd`
// (written by the script with `adb shell run-as`), deletes it, runs it and
// prints one line to logcat:
//
//   HACHI_E2E {"nonce":…,"cmd":…,"tracked":…,"distinct_id":…,…}
//
// Commands (one line, space separated):
//   online <nonce> <user>   10 events, identify(user), people.set, 20 events, flush
//   offline <nonce>         40 events, flush
//   flush <nonce>           flush
//   status <nonce>          report only
import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:hachi_flutter/hachi_flutter.dart';
import 'package:path_provider/path_provider.dart';

const e2eEvent = 'm25_e2e';

class E2eDriver {
  E2eDriver(this._ready);

  final Future<void> _ready;
  int _tracked = 0;
  bool _busy = false;

  Future<void> start() async {
    await _ready;
    final dir = (await getApplicationSupportDirectory()).path;
    final file = File('$dir/hachi_e2e_cmd');
    _report({'cmd': 'started'});
    Timer.periodic(const Duration(seconds: 1), (_) => _poll(file));
  }

  Future<void> _poll(File file) async {
    if (_busy || !file.existsSync()) return;
    _busy = true;
    try {
      final args = file.readAsStringSync().trim().split(RegExp(r'\s+'));
      file.deleteSync();
      await _run(args);
    } catch (e) {
      _report({'cmd': 'error', 'error': '$e'});
    } finally {
      _busy = false;
    }
  }

  Future<void> _run(List<String> args) async {
    final cmd = args[0];
    final nonce = args.length > 1 ? args[1] : '';
    switch (cmd) {
      case 'online':
        _track(cmd, 10);
        Hachi.identify(args[2]);
        Hachi.people.set({'plan': 'e2e', 'device_run': nonce});
        _track(cmd, 20);
        await Hachi.flush();
      case 'offline':
        _track(cmd, 40);
        await Hachi.flush();
      case 'flush':
        await Hachi.flush();
      case 'status':
        break;
      default:
        throw ArgumentError('unknown command $cmd');
    }
    _report({'nonce': nonce, 'cmd': cmd});
  }

  void _track(String phase, int n) {
    for (var i = 0; i < n; i++) {
      Hachi.track(e2eEvent, {'phase': phase, 'i': i});
      _tracked++;
    }
  }

  void _report(Map<String, Object?> m) {
    debugPrint('HACHI_E2E ${jsonEncode({
          ...m,
          'tracked': _tracked,
          'distinct_id': Hachi.distinctId,
          'anon_id': Hachi.anonymousId,
          'session_id': Hachi.sessionId,
          'opted_out': Hachi.isOptedOut,
        })}');
  }
}
