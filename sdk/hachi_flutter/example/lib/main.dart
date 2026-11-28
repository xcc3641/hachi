// hachi_flutter example.
//
//   flutter build apk --debug \
//     --dart-define=HACHI_ENDPOINT=http://127.0.0.1:18130 \
//     --dart-define=HACHI_API_KEY=hk_pub_… \
//     --dart-define=HACHI_E2E=true          # only for tool/e2e_device.sh
import 'dart:async';

import 'package:flutter/material.dart';
import 'package:hachi_flutter/hachi_flutter.dart';

import 'e2e.dart';

const _endpoint = String.fromEnvironment('HACHI_ENDPOINT',
    defaultValue: 'http://127.0.0.1:18130');
const _apiKey = String.fromEnvironment('HACHI_API_KEY');
const _e2e = bool.fromEnvironment('HACHI_E2E');

void main() {
  // Not awaited: calls made before init finishes are kept and applied.
  final ready = Hachi.init(HachiOptions(
    endpoint: _endpoint,
    apiKey: _apiKey,
    environment: 'example',
    debug: _e2e,
  ));
  runApp(const ExampleApp());
  if (_e2e) E2eDriver(ready).start();
}

class ExampleApp extends StatelessWidget {
  const ExampleApp({super.key});

  @override
  Widget build(BuildContext context) => MaterialApp(
        title: 'hachi example',
        theme: ThemeData(colorSchemeSeed: Colors.indigo),
        home: const HomePage(),
      );
}

class HomePage extends StatefulWidget {
  const HomePage({super.key});

  @override
  State<HomePage> createState() => _HomePageState();
}

class _HomePageState extends State<HomePage> {
  StreamSubscription<HachiIdentity>? _sub;
  int _calls = 0;

  @override
  void initState() {
    super.initState();
    _sub = Hachi.identityChanges.listen((_) => setState(() {}));
  }

  @override
  void dispose() {
    _sub?.cancel();
    super.dispose();
  }

  Future<void> _run(FutureOr<void> Function() action) async {
    await action();
    if (mounted) setState(() => _calls++);
  }

  @override
  Widget build(BuildContext context) {
    final actions = <String, FutureOr<void> Function()>{
      'track': () => Hachi.track('button_tap', {'at': DateTime.now()}),
      'track ×50': () {
        for (var i = 0; i < 50; i++) {
          Hachi.track('burst', {'i': i});
        }
      },
      'identify': () => Hachi.identify('example-user'),
      'people set': () => Hachi.people.set({'plan': 'pro', 'locale': 'ja'}),
      'flush': Hachi.flush,
      Hachi.isOptedOut ? 'opt in' : 'opt out':
          Hachi.isOptedOut ? Hachi.optIn : Hachi.optOut,
      'reset': Hachi.reset,
    };
    return Scaffold(
      appBar: AppBar(title: const Text('hachi example')),
      body: ListView(
        padding: const EdgeInsets.all(16),
        children: [
          if (_apiKey.isEmpty)
            const Text('HACHI_API_KEY is not set; nothing will be accepted.'),
          _row('distinctId', Hachi.distinctId),
          _row('sessionId', Hachi.sessionId),
          _row('opted out', '${Hachi.isOptedOut}'),
          _row('calls', '$_calls'),
          const SizedBox(height: 16),
          Wrap(
            spacing: 8,
            runSpacing: 8,
            children: [
              for (final e in actions.entries)
                FilledButton.tonal(
                    onPressed: () => _run(e.value), child: Text(e.key)),
            ],
          ),
        ],
      ),
    );
  }

  Widget _row(String k, String v) => Padding(
        padding: const EdgeInsets.symmetric(vertical: 4),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            SizedBox(width: 96, child: Text(k)),
            Expanded(child: SelectableText(v.isEmpty ? '—' : v)),
          ],
        ),
      );
}
