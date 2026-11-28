/// hachi analytics without Flutter: [HachiCore] with every I/O injected
/// through [HachiOptions]. Runs under `dart test` and in plain Dart
/// programs. Apps use `package:hachi_flutter/hachi_flutter.dart`.
library;

export 'src/core/core.dart' show HachiCore, keyHash, maxPreInitRecords;
export 'src/core/options.dart';
export 'src/core/props.dart' show FixReason, cleanProps, limitProps;
export 'src/queue/limits.dart' show DropReason;
export 'src/version.dart' show sdkVersion;
