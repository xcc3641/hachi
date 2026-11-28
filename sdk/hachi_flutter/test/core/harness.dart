import 'dart:io';
import 'dart:math';

import 'package:hachi_flutter/hachi_core.dart';

import '../support/batch_server.dart';
import '../support/fakes.dart';

const testKey = 'hk_pub_0123456789abcdef0123456789abcdef';

const testDevice = HachiDeviceInfo(
  platform: 'ios',
  os: 'iOS',
  osVersion: '18.1',
  appVersion: '1.5.2',
  build: '27',
  deviceModel: 'iPhone16,2',
);

final uuidRe = RegExp(
    r'^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$');

/// One temp directory, one fake clock, one local server; cores built on
/// them share the directory like restarts of the same app.
class Harness {
  Harness._(this.dir, this.server);

  static Future<Harness> start() async => Harness._(
      await Directory.systemTemp.createTemp('hachi_core_test_'),
      await BatchServer.start());

  final Directory dir;
  BatchServer server;
  final time = FakeTime();
  final errors = <Object>[];
  final _cores = <HachiCore>[];
  var _seed = 1;

  String get root => '${dir.path}/hachi/${keyHash(testKey)}';

  HachiOptions options({
    bool optOutByDefault = false,
    bool clearQueueOnOptOut = true,
    String apiKey = testKey,
    String? endpoint,
  }) =>
      HachiOptions(
        endpoint: endpoint ?? server.endpoint,
        apiKey: apiKey,
        environment: 'test',
        optOutByDefault: optOutByDefault,
        clearQueueOnOptOut: clearQueueOnOptOut,
        onError: (e, _) => errors.add(e),
        storageDirectory: dir.path,
        now: time.now,
        timer: time.timer,
        random: Random(_seed++),
        deviceInfo: () async => testDevice,
        locale: () => 'ja_JP',
      );

  /// A core that is not initialised yet.
  HachiCore core() {
    final c = HachiCore();
    _cores.add(c);
    return c;
  }

  /// A started core.
  Future<HachiCore> open({
    bool optOutByDefault = false,
    bool clearQueueOnOptOut = true,
  }) async {
    final c = core();
    await c.init(options(
        optOutByDefault: optOutByDefault,
        clearQueueOnOptOut: clearQueueOnOptOut));
    return c;
  }

  /// Simulates an app restart: closes [c] (state on disk) and opens a new
  /// core on the same directory.
  Future<HachiCore> restart(HachiCore c, {bool optOutByDefault = false}) async {
    await c.close();
    return open(optOutByDefault: optOutByDefault);
  }

  /// Sealed segments plus the open one in q/.
  List<String> queueFiles() => Directory('$root/q').existsSync()
      ? (Directory('$root/q')
          .listSync()
          .map((f) => f.uri.pathSegments.last)
          .where((n) => n.endsWith('.seg') || n.endsWith('.open'))
          .toList()
        ..sort())
      : const [];

  Future<void> dispose() async {
    for (final c in _cores) {
      await c.close();
    }
    await server.close();
    await dir.delete(recursive: true);
  }
}
