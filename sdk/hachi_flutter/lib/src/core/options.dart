import 'dart:io';
import 'dart:math';

import '../queue/queue.dart';

/// Static device and app fields of the `ctx` record (docs/wire.md section 3).
///
/// Any field may be null: what could not be read is left out of `ctx`.
class HachiDeviceInfo {
  const HachiDeviceInfo({
    this.platform,
    this.os,
    this.osVersion,
    this.appVersion,
    this.build,
    this.deviceModel,
  });

  /// `ios`, `android`, `macos`, `web` …
  final String? platform;

  /// `iOS`, `Android` …
  final String? os;
  final String? osVersion;

  /// `PackageInfo.version`, e.g. `1.5.2`.
  final String? appVersion;

  /// `PackageInfo.buildNumber`, e.g. `349`.
  final String? build;

  /// Hardware model, e.g. `iPhone16,2` or `Pixel 8`.
  final String? deviceModel;
}

/// Reads [HachiDeviceInfo] once, during `init`.
typedef HachiDeviceInfoLoader = Future<HachiDeviceInfo> Function();

/// Current locale tag (`ja_JP`), read whenever a new segment starts.
typedef HachiLocaleReader = String? Function();

/// Called with every error the SDK swallows. Never rethrow from it.
typedef HachiErrorHandler = void Function(Object error, StackTrace stack);

/// Configuration of `Hachi.init`.
///
/// Only [endpoint] and [apiKey] are required. The fields under "test
/// injection" replace real I/O; apps leave them null.
class HachiOptions {
  const HachiOptions({
    required this.endpoint,
    required this.apiKey,
    this.environment = 'production',
    this.flushInterval = const Duration(seconds: 10),
    this.flushAt = 50,
    this.maxQueueBytes = 5 << 20,
    this.connectTimeout = const Duration(seconds: 10),
    this.requestTimeout = const Duration(seconds: 30),
    this.sessionTimeout = const Duration(minutes: 30),
    this.optOutByDefault = false,
    this.clearQueueOnOptOut = true,
    this.debug = false,
    this.onError,
    this.storageDirectory,
    this.now,
    this.timer,
    this.random,
    this.httpClient,
    this.deviceInfo,
    this.locale,
  });

  /// Server base URL, e.g. `https://hachi.example.com`. Records go to
  /// `<endpoint>/v1/batch`.
  final String endpoint;

  /// Ingest key, `hk_pub_` + 32 hex.
  final String apiKey;

  /// Sent as `ctx.env`: `production`, `staging`, `debug` …
  final String environment;

  /// A segment is sealed (and sent) at most this long after its first
  /// record.
  final Duration flushInterval;

  /// A segment is sealed (and sent) once it holds this many records.
  final int flushAt;

  /// Cap of the on-disk queue; over it the oldest segments are deleted and
  /// counted.
  final int maxQueueBytes;

  final Duration connectTimeout;

  /// Whole request: connect, upload, response.
  final Duration requestTimeout;

  /// No `track` and no return to the foreground for this long starts a new
  /// session.
  final Duration sessionTimeout;

  /// Opted out until `optIn()` when nothing is stored yet.
  final bool optOutByDefault;

  /// `optOut()` deletes everything queued. When false the queue is kept
  /// (and not sent) until `optIn()`.
  final bool clearQueueOnOptOut;

  /// Prints swallowed errors and send outcomes.
  final bool debug;

  /// Receives every error the SDK swallows.
  final HachiErrorHandler? onError;

  // --- test injection ---

  /// Base directory; the queue lives in `<dir>/hachi/<key hash>/`.
  /// Default: the application support directory.
  final String? storageDirectory;

  /// Wall clock in Unix ms. Default: `DateTime.now()`.
  final NowMs? now;

  /// Timer factory (segment age, back-off). Default: `Timer`.
  final TimerFactory? timer;

  /// Source of UUIDs and jitter. Default: `Random.secure()`.
  final Random? random;

  /// HTTP client factory. Default: `HttpClient.new`.
  final HttpClient Function()? httpClient;

  /// Device fields of `ctx`. Default: `device_info_plus` +
  /// `package_info_plus`.
  final HachiDeviceInfoLoader? deviceInfo;

  /// Locale of `ctx`. Default: `PlatformDispatcher.instance.locale`.
  final HachiLocaleReader? locale;
}

/// Platform fallbacks the Flutter shell hands to `HachiCore.init`. Every
/// non-null field of [HachiOptions] takes precedence.
class HachiPlatform {
  const HachiPlatform({
    this.storageDirectory,
    this.deviceInfo,
    this.locale,
    this.persistent = true,
  });

  final Future<String?> Function()? storageDirectory;
  final HachiDeviceInfoLoader? deviceInfo;
  final HachiLocaleReader? locale;

  /// False on the web: memory only, nothing written, nothing sent.
  final bool persistent;
}

/// Who the SDK thinks the user is right now.
class HachiIdentity {
  const HachiIdentity({
    required this.distinctId,
    required this.anonymousId,
    required this.sessionId,
  });

  /// The id events are sent with: the `identify` id, else [anonymousId].
  final String distinctId;

  /// Generated on first start and by `reset()`.
  final String anonymousId;

  final String sessionId;

  bool get isIdentified => distinctId != anonymousId;

  @override
  bool operator ==(Object other) =>
      other is HachiIdentity &&
      other.distinctId == distinctId &&
      other.anonymousId == anonymousId &&
      other.sessionId == sessionId;

  @override
  int get hashCode => Object.hash(distinctId, anonymousId, sessionId);

  @override
  String toString() =>
      'HachiIdentity(distinctId: $distinctId, anonymousId: $anonymousId, '
      'sessionId: $sessionId)';
}

/// A `track` call that was queued, as sent (super properties merged,
/// limits applied).
class HachiTrackedEvent {
  const HachiTrackedEvent({
    required this.name,
    required this.properties,
    required this.timestampMs,
    required this.distinctId,
    required this.sessionId,
  });

  final String name;
  final Map<String, Object?> properties;
  final int timestampMs;
  final String distinctId;
  final String sessionId;
}

/// `Hachi.people`: profile operations on the current distinct id.
abstract interface class HachiPeople {
  /// Overwrites these profile properties.
  void set(Map<String, Object?> properties);

  /// Sets only the properties the profile does not have yet (the server
  /// guarantees it; nothing is remembered locally).
  void setOnce(Map<String, Object?> properties);

  /// Deletes these profile properties.
  void unset(List<String> keys);
}
