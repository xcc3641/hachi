// End-to-end check against a running `hachi serve`: enqueue 120 records,
// flush, and require every request to be a 2xx with no rejections.
//
//   dart run tool/e2e_batch.dart http://127.0.0.1:18130 hk_pub_<32 hex>
import 'dart:io';
import 'dart:math';

import 'package:hachi_flutter/src/queue/queue.dart';
import 'package:hachi_flutter/src/transport/transport.dart';

Future<void> main(List<String> args) async {
  if (args.length != 2) {
    stderr.writeln('usage: dart run tool/e2e_batch.dart <endpoint> <key>');
    exit(2);
  }
  final dir = await Directory.systemTemp.createTemp('hachi_e2e_');
  final random = Random.secure();
  final q = await SegmentQueue.open(dir.path,
      context: () => {
            'platform': 'ios',
            'os': 'iOS',
            'app_version': '0.0.0',
            'sdk': 'hachi_flutter/0.1.0',
            'env': 'debug',
          });
  final s =
      Sender(q, SenderConfig(endpoint: Uri.parse(args[0]), apiKey: args[1]));
  var accepted = 0, ctxLines = 0, rejected = 0, failures = 0;
  s.onOutcome = (seg, o) {
    stdout.writeln('${seg.name}: ${seg.records} records → $o '
        'accepted=${o.accepted}');
    if (o.kind == OutcomeKind.success) {
      accepted += o.accepted ?? 0;
      ctxLines += seg.lines - seg.records;
      rejected += o.rejected.length;
    } else {
      failures++;
    }
  };
  const n = 120;
  final session = uuidV4(random);
  for (var i = 0; i < n; i++) {
    q.enqueue({
      't': 'track',
      'id': uuidV4(random),
      'ts': DateTime.now().millisecondsSinceEpoch,
      'n': 'e2e_event',
      'd': 'e2e-user',
      's': session,
      'p': {'i': i, 'lane': 'c'},
    });
  }
  await s.flush();
  await s.close();
  await q.close();
  final left = q.sealedCount;
  await dir.delete(recursive: true);
  stdout.writeln('records=$n accepted=$accepted (ctx lines $ctxLines) '
      'rejected=$rejected failures=$failures left_in_queue=$left');
  final ok =
      failures == 0 && rejected == 0 && accepted - ctxLines == n && left == 0;
  stdout.writeln(ok ? 'E2E OK' : 'E2E FAILED');
  exit(ok ? 0 : 1);
}
