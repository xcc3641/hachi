// End-to-end check of HachiCore against a running `hachi serve`: real
// HttpClient, temp directory, injected device info.
//
//   dart run tool/e2e_core.dart http://127.0.0.1:18130 hk_pub_<32 hex>
//
// Sends 100 `m23_e2e` events (super props, identify halfway), people
// set / setOnce / unset, and three over-limit events (long name, 300
// props, 50 KB of props) that must arrive truncated, not rejected.
// Prints the ids to look up in ClickHouse / Postgres.
import 'dart:io';

import 'package:hachi_flutter/hachi_core.dart';
import 'package:hachi_flutter/src/transport/transport.dart';

Future<void> main(List<String> args) async {
  if (args.length != 2) {
    stderr.writeln('usage: dart run tool/e2e_core.dart <endpoint> <key>');
    exit(2);
  }
  final dir = await Directory.systemTemp.createTemp('hachi_e2e_core_');
  final errors = <Object>[];
  final core = HachiCore();
  // Calls before init are buffered and applied in order.
  core.registerSuperProperties({'vip_active': false, 'lane': 'c'});
  await core.init(HachiOptions(
    endpoint: args[0],
    apiKey: args[1],
    environment: 'debug',
    storageDirectory: dir.path,
    onError: (e, _) => errors.add(e),
    deviceInfo: () async => const HachiDeviceInfo(
      platform: 'ios',
      os: 'iOS',
      osVersion: '18.1',
      appVersion: '9.9.9-m23',
      build: '2301',
      deviceModel: 'iPhone16,2',
    ),
    locale: () => 'ja_JP',
  ));
  var requests = 0, rejected = 0, failures = 0, accepted = 0;
  core.debugIoSink!.sender!.onOutcome = (seg, o) {
    stdout.writeln('${seg.name}: ${seg.records} records → $o');
    requests++;
    if (o.kind == OutcomeKind.success) {
      accepted += o.accepted ?? 0;
      rejected += o.rejected.length;
    } else {
      failures++;
    }
  };
  final anon = core.anonymousId;
  final user = 'm23-user-${DateTime.now().millisecondsSinceEpoch}';
  for (var i = 0; i < 100; i++) {
    if (i == 50) {
      core.identify(user);
      core.people.set({'locale': 'ja', 'vip_active': true, 'drop_me': 1});
      core.people.setOnce({'first_seen_at': DateTime.now()});
      core.people.unset(['drop_me']);
      core.registerSuperProperties({'vip_active': true});
    }
    core.track('m23_e2e', {
      'i': i,
      'duration_ms': 1000 + i,
      'tags': ['a', 'b'],
      'meta': {'nested': true, 'at': DateTime.utc(2026, 11, 27)},
      'skip': null,
    });
  }
  core.track('m23_trunc_${'x' * 190}');
  core.track('m23_trunc_count', {for (var i = 0; i < 300; i++) 'k$i': i});
  core.track('m23_trunc_size', {for (var i = 0; i < 50; i++) 'k$i': 'y' * 1000});
  await core.flush();
  final left = core.debugIoSink!.queue.sealedCount;
  await core.close();
  await dir.delete(recursive: true);
  stdout
    ..writeln('anon=$anon user=$user session=${core.sessionId}')
    ..writeln('requests=$requests accepted=$accepted rejected=$rejected '
        'failures=$failures left_in_queue=$left errors=$errors');
  final ok = failures == 0 && rejected == 0 && left == 0 && errors.isEmpty;
  stdout.writeln(ok ? 'E2E OK' : 'E2E FAILED');
  exit(ok ? 0 : 1);
}
