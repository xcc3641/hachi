import 'dart:io' show Platform;

import 'package:device_info_plus/device_info_plus.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter/widgets.dart';
import 'package:package_info_plus/package_info_plus.dart';
import 'package:path_provider/path_provider.dart';

import '../core/core.dart';
import '../core/options.dart';

/// The real platform behind [HachiCore] in a Flutter app.
HachiPlatform flutterPlatform() => HachiPlatform(
      storageDirectory: kIsWeb
          ? null
          : () async => (await getApplicationSupportDirectory()).path,
      deviceInfo: loadDeviceInfo,
      locale: () => PlatformDispatcher.instance.locale.toString(),
      persistent: !kIsWeb,
    );

/// `ctx` fields from `package_info_plus`, `device_info_plus` and
/// `dart:io`. Each source may fail on its own; what fails stays empty.
/// No advertising id, no IP, no location.
Future<HachiDeviceInfo> loadDeviceInfo() async {
  String? appVersion, build, platform, os, osVersion, model;
  try {
    final p = await PackageInfo.fromPlatform();
    appVersion = p.version;
    build = p.buildNumber;
  } catch (_) {}
  if (kIsWeb) {
    platform = 'web';
  } else {
    platform = Platform.operatingSystem;
    try {
      final d = DeviceInfoPlugin();
      if (Platform.isIOS) {
        final i = await d.iosInfo;
        os = i.systemName;
        osVersion = i.systemVersion;
        model = i.utsname.machine;
      } else if (Platform.isAndroid) {
        final a = await d.androidInfo;
        os = 'Android';
        osVersion = a.version.release;
        model = a.model;
      } else if (Platform.isMacOS) {
        final m = await d.macOsInfo;
        os = 'macOS';
        osVersion = '${m.majorVersion}.${m.minorVersion}.${m.patchVersion}';
        model = m.model;
      } else {
        os = Platform.operatingSystem;
        osVersion = Platform.operatingSystemVersion;
      }
    } catch (_) {}
  }
  return HachiDeviceInfo(
    platform: platform,
    os: os,
    osVersion: osVersion,
    appVersion: appVersion,
    build: build,
    deviceModel: model,
  );
}

/// Seals on the way to the background, sends again on the way back.
class HachiLifecycleObserver with WidgetsBindingObserver {
  HachiLifecycleObserver(this._core);

  final HachiCore _core;
  bool _away = false;

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    switch (state) {
      case AppLifecycleState.inactive:
      case AppLifecycleState.hidden:
      case AppLifecycleState.paused:
      case AppLifecycleState.detached:
        if (_away) return;
        _away = true;
        _core.background().ignore();
      case AppLifecycleState.resumed:
        if (!_away) return;
        _away = false;
        _core.foreground().ignore();
    }
  }
}
