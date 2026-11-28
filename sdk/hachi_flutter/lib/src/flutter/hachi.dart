import 'package:flutter/widgets.dart';

import '../core/core.dart';
import '../core/options.dart';
import 'platform.dart';

/// hachi product analytics.
///
/// ```dart
/// await Hachi.init(HachiOptions(
///   endpoint: 'https://hachi.example.com',
///   apiKey: 'hk_pub_…',
///   environment: 'production',
/// ));
/// Hachi.track('export_done', {'duration_ms': 1200});
/// ```
///
/// Everything except [init], [flush], [optOut] and [optIn] returns
/// synchronously, and nothing ever throws: errors go to
/// [HachiOptions.onError]. Calls made before [init] finishes are kept
/// (up to 100 events / profile updates) and applied in order.
abstract final class Hachi {
  static final HachiCore _core = HachiCore();
  static HachiLifecycleObserver? _observer;

  /// Starts the SDK: loads the stored identity, opens the offline queue,
  /// reads the device context, then applies the calls made so far.
  ///
  /// Calling it again returns the same Future; a different endpoint or
  /// api key is ignored and reported to [HachiOptions.onError]. Never
  /// fails; if the storage directory cannot be used the SDK runs
  /// memory-only.
  static Future<void> init(HachiOptions options) {
    WidgetsFlutterBinding.ensureInitialized();
    if (_observer == null) {
      final o = _observer = HachiLifecycleObserver(_core);
      WidgetsBinding.instance.addObserver(o);
    }
    return _core.init(options, platform: flutterPlatform());
  }

  /// Records event [name] with [properties].
  ///
  /// Values may be String, num, bool, DateTime (sent as ISO-8601 UTC),
  /// List and Map (kept as JSON). A null value drops its key; NaN and
  /// Infinity drop their key; other objects are sent as `toString()`.
  /// Super properties are merged in at this moment (the event's own keys
  /// win). Names over 128 characters, more than 255 properties or over
  /// 32 KB are truncated (and counted).
  static void track(String name, [Map<String, Object?>? properties]) =>
      _core.track(name, properties);

  /// Adds [properties] to every later event, overwriting same-named super
  /// properties. Persisted.
  static void registerSuperProperties(Map<String, Object?> properties) =>
      _core.registerSuperProperties(properties);

  /// Like [registerSuperProperties], but keeps keys already registered.
  static void registerSuperPropertiesOnce(Map<String, Object?> properties) =>
      _core.registerSuperPropertiesOnce(properties);

  /// Removes one super property.
  static void unregisterSuperProperty(String key) =>
      _core.unregisterSuperProperty(key);

  /// Current super properties (a copy).
  static Map<String, Object?> get superProperties => _core.superProperties;

  /// Later events are sent as [id]. Queues one `identify` record linking
  /// the anonymous id to [id]; identifying with the current id again does
  /// nothing.
  static void identify(String id) => _core.identify(id);

  /// Forgets the user: new anonymous id, new session; super properties are
  /// cleared unless [keepSuperProperties]. Works while opted out.
  static void reset({bool keepSuperProperties = false}) =>
      _core.reset(keepSuperProperties: keepSuperProperties);

  /// Profile operations on the current distinct id.
  static HachiPeople get people => _core.people;

  /// Stops collecting and sending, and deletes what is queued (see
  /// [HachiOptions.clearQueueOnOptOut]). Persisted. Calls made while opted
  /// out are dropped.
  static Future<void> optOut() => _core.optOut();

  /// Resumes collecting and sending. Persisted.
  static Future<void> optIn() => _core.optIn();

  static bool get isOptedOut => _core.isOptedOut;

  /// Sends everything queued now. Completes after this send attempt,
  /// successful or not; never fails.
  static Future<void> flush() => _core.flush();

  /// The id events are sent with. Empty until [init] finished.
  static String get distinctId => _core.distinctId;

  /// The anonymous id (generated on first start and by [reset]).
  static String get anonymousId => _core.anonymousId;

  /// Current session id; a new one starts after 30 minutes without
  /// events or foreground.
  static String get sessionId => _core.sessionId;

  /// Distinct id, anonymous id and session id together.
  static HachiIdentity get identity => _core.identity;

  /// Emits after [init] and on every [identify], [reset] and session
  /// change.
  static Stream<HachiIdentity> get identityChanges => _core.identityChanges;

  /// Emits every queued [track] as it will be sent.
  static Stream<HachiTrackedEvent> get trackedEvents => _core.trackedEvents;

  static bool get isReady => _core.isReady;
}
