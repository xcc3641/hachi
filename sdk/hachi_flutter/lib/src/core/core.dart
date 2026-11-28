import 'dart:async';
import 'dart:convert';
import 'dart:math';

import '../queue/queue.dart';
import '../transport/transport.dart';
import '../version.dart';
import 'options.dart';
import 'props.dart';
import 'sink.dart';

/// Keys of `state.json` owned by [HachiCore].
abstract final class StateKeys {
  static const anonymousId = 'anon_id';
  static const distinctId = 'distinct_id'; // only while identified
  static const sessionId = 'session_id';
  static const sessionLastMs = 'session_last_ms';
  static const superProps = 'super_props';
  static const optedOut = 'opted_out';
}

/// Most record-producing calls kept before `init` finishes.
const maxPreInitRecords = 100;

/// `session_last_ms` is written at most once per this many ms of activity
/// (and on every session change and app-to-background).
const sessionPersistStepMs = 60 * 1000;

/// The analytics client without Flutter (docs/flutter-sdk.md sections 3, 6,
/// 7, 8). All I/O comes from [HachiOptions] / [HachiPlatform], so it runs
/// under `dart test`. `Hachi` is a static facade over one instance.
///
/// Every public method returns synchronously (or a Future that never
/// fails) and never throws: errors go to [HachiOptions.onError].
///
/// Calls made before [init] has finished are kept in memory in call order
/// (record-producing ones up to [maxPreInitRecords], oldest dropped and
/// counted) and applied once the state is loaded. Their `id` and `ts` are
/// fixed at call time (system clock).
class HachiCore {
  HachiCore();

  // ---- before init
  final _pending = <_Op>[];
  int _pendingRecords = 0;
  int _preInitDropped = 0;
  bool? _pendingOptOut;
  final _preInitRandom = Random.secure();

  // ---- init
  Future<void>? _init;
  HachiOptions? _options;
  bool _ready = false;
  bool _closed = false;

  // ---- live
  RecordSink? _sink;
  NowMs _now = systemNowMs;
  Random _random = Random.secure();
  String _anonId = '';
  String _distinctId = '';
  String _sessionId = '';
  int _lastActivityMs = 0;
  int _persistedActivityMs = 0;
  Map<String, Object?> _superProps = {};
  bool _optedOut = false;

  final _identity = StreamController<HachiIdentity>.broadcast();
  final _tracked = StreamController<HachiTrackedEvent>.broadcast();

  late final HachiPeople people = _People(this);

  // ---------------------------------------------------------------------
  // Lifecycle

  /// Loads the state, opens the queue and applies the calls made so far.
  ///
  /// Idempotent: every call returns the first call's Future. A later call
  /// with a different endpoint or api key is ignored (reported to
  /// `onError`). Never fails: when the storage directory cannot be used
  /// the SDK runs memory-only (nothing persisted or sent).
  Future<void> init(HachiOptions options, {HachiPlatform? platform}) {
    final running = _init;
    if (running != null) {
      final first = _options!;
      if (first.apiKey != options.apiKey ||
          first.endpoint != options.endpoint) {
        _reportTo(
          options,
          StateError('Hachi.init: already initialised for '
              '${first.endpoint}; a different endpoint or apiKey is '
              'ignored'),
          StackTrace.current,
        );
      }
      return running;
    }
    _options = options;
    return _init = _start(options, platform ?? const HachiPlatform())
        .catchError((Object e, StackTrace st) => _report(e, st));
  }

  /// Whether [init] has finished.
  bool get isReady => _ready;

  Future<void> _start(HachiOptions o, HachiPlatform platform) async {
    _now = o.now ?? systemNowMs;
    _random = o.random ?? Random.secure();
    final info = await _deviceInfo(o, platform);
    final locale = o.locale ?? platform.locale;
    final timer = o.timer ?? systemTimer;

    Map<String, Object?> ctx() {
      String? loc;
      try {
        loc = locale?.call();
      } catch (_) {}
      final m = <String, Object?>{};
      void put(String k, String? v) {
        if (v != null && v.isNotEmpty) m[k] = v;
      }

      put('platform', info.platform);
      put('os', info.os);
      put('os_version', info.osVersion);
      put('app_version', info.appVersion);
      put('build', info.build);
      put('device_model', info.deviceModel);
      put('locale', loc);
      m['tz_offset'] =
          DateTime.fromMillisecondsSinceEpoch(_now()).timeZoneOffset.inMinutes;
      put('sdk', sdkUserAgent);
      put('env', o.environment);
      return m;
    }

    RecordSink? sink;
    String? base;
    if (platform.persistent) {
      try {
        base = o.storageDirectory ?? await platform.storageDirectory?.call();
      } catch (e, st) {
        _report(e, st);
      }
    }
    if (base != null) {
      try {
        sink = await openIoSink(
          '$base/hachi/${keyHash(o.apiKey)}',
          context: ctx,
          queueConfig: QueueConfig(
            maxSegmentRecords: o.flushAt,
            maxSegmentAge: o.flushInterval,
            maxTotalBytes: o.maxQueueBytes,
          ),
          senderConfig: SenderConfig(
            endpoint: Uri.parse(o.endpoint),
            apiKey: o.apiKey,
            connectTimeout: o.connectTimeout,
            requestTimeout: o.requestTimeout,
          ),
          now: _now,
          timer: timer,
          random: _random,
          httpClient: o.httpClient,
          onOutcome: o.debug
              ? (seg, out) => _log('${seg.name}: ${seg.records} records → '
                  '$out')
              : null,
        );
      } catch (e, st) {
        _report(e, st);
      }
    }
    _sink = sink ??= MemorySink();
    _load(sink.state, o);
    _ready = true;

    // Init is an activity (a cold start is a return to the foreground).
    _touchSession(_now(), emit: false);
    for (final op in _pending) {
      try {
        op.apply(this);
      } catch (e, st) {
        _report(e, st);
      }
    }
    _pending.clear();
    if (!_optedOut && _preInitDropped > 0) {
      sink.state.addDropped(FixReason.preInitOverflow, _preInitDropped);
    }
    _preInitDropped = 0;
    _emitIdentity();
    if (!_optedOut) sink.startSending(); // leftovers of the last run
  }

  Future<HachiDeviceInfo> _deviceInfo(
    HachiOptions o,
    HachiPlatform platform,
  ) async {
    final load = o.deviceInfo ?? platform.deviceInfo;
    if (load == null) return const HachiDeviceInfo();
    try {
      return await load().timeout(const Duration(seconds: 3));
    } catch (e, st) {
      _report(e, st);
      return const HachiDeviceInfo();
    }
  }

  void _load(HachiState s, HachiOptions o) {
    final anon = s[StateKeys.anonymousId];
    if (anon is String && anon.isNotEmpty) {
      _anonId = anon;
    } else {
      // First start, or state.json was unreadable (counted state_reset).
      _anonId = _uuid();
      s.set(StateKeys.anonymousId, _anonId);
    }
    final d = s[StateKeys.distinctId];
    _distinctId = d is String && d.isNotEmpty ? d : _anonId;
    final sid = s[StateKeys.sessionId];
    _sessionId = sid is String ? sid : '';
    final last = s[StateKeys.sessionLastMs];
    _lastActivityMs = _persistedActivityMs = last is int ? last : 0;
    final sp = s[StateKeys.superProps];
    _superProps = sp is Map<String, Object?> ? Map.of(sp) : {};
    final out = s[StateKeys.optedOut];
    _optedOut = out is bool ? out : o.optOutByDefault;
  }

  /// Seals and sends everything queued. Completes after this send attempt,
  /// whatever its result. Waits for a pending [init]; returns at once when
  /// [init] was never called or the user opted out.
  Future<void> flush() async {
    try {
      final init = _init;
      if (init == null) return;
      await init;
      if (_optedOut || _closed) return;
      await _sink!.flush();
    } catch (e, st) {
      _report(e, st);
    }
  }

  /// App went to the background: seal the open segment (which triggers a
  /// send) and write the state.
  Future<void> background() async {
    if (!_ready || _closed) return;
    try {
      _persistActivity();
      await _sink!.seal();
      await _sink!.state.flush();
    } catch (e, st) {
      _report(e, st);
    }
  }

  /// App came to the foreground: counts as activity (may start a new
  /// session) and sends what is queued, skipping the back-off.
  Future<void> foreground() async {
    if (!_ready || _closed) return;
    try {
      _touchSession(_now());
      if (!_optedOut) await _sink!.foreground();
    } catch (e, st) {
      _report(e, st);
    }
  }

  /// Writes everything to disk and stops. Further calls are ignored.
  Future<void> close() async {
    final init = _init;
    if (init != null) await init;
    if (_closed) return;
    _closed = true;
    try {
      _persistActivity();
      await _sink?.close();
    } catch (e, st) {
      _report(e, st);
    }
    await _identity.close();
    await _tracked.close();
  }

  // ---------------------------------------------------------------------
  // Identity

  /// Current distinct id; empty before [init] finished.
  String get distinctId => _distinctId;

  /// Anonymous id; empty before [init] finished.
  String get anonymousId => _anonId;

  /// Current session id; empty before [init] finished.
  String get sessionId => _sessionId;

  HachiIdentity get identity => HachiIdentity(
        distinctId: _distinctId,
        anonymousId: _anonId,
        sessionId: _sessionId,
      );

  /// Emits after [init] and whenever the distinct id, the anonymous id or
  /// the session changes. Broadcast, asynchronous.
  Stream<HachiIdentity> get identityChanges => _identity.stream;

  /// Emits every queued `track`, as sent. Broadcast, asynchronous.
  Stream<HachiTrackedEvent> get trackedEvents => _tracked.stream;

  /// Later records use [id] as distinct id; queues one `identify` record
  /// (`a` = anonymous id, `d` = [id]). Identifying with the current id
  /// again does nothing (also across restarts).
  void identify(String id) {
    _guard(() {
      if (id.isEmpty) {
        throw ArgumentError.value(id, 'id', 'must not be empty');
      }
      _call(_IdentifyOp(id, _ts(), _newId()));
    });
  }

  void _identify(_IdentifyOp op) {
    if (_optedOut || op.distinctId == _distinctId) return;
    if (op.distinctId != _anonId) {
      _sink!.enqueue({
        't': 'identify',
        'id': op.id,
        'ts': op.ts,
        'd': op.distinctId,
        'a': _anonId,
      });
    }
    _distinctId = op.distinctId;
    _state.set(
        StateKeys.distinctId, _distinctId == _anonId ? null : _distinctId);
    _emitIdentity();
  }

  /// New anonymous id and new session; super properties are cleared unless
  /// [keepSuperProperties]. Queues nothing. Works while opted out.
  void reset({bool keepSuperProperties = false}) {
    _guard(() => _call(_ResetOp(keepSuperProperties)));
  }

  void _reset(bool keepSuperProperties) {
    _anonId = _uuid();
    _distinctId = _anonId;
    _newSession(_now());
    if (!keepSuperProperties) _superProps = {};
    _state
      ..set(StateKeys.anonymousId, _anonId)
      ..set(StateKeys.distinctId, null)
      ..set(StateKeys.superProps, keepSuperProperties ? _superProps : null);
    _emitIdentity();
  }

  // ---------------------------------------------------------------------
  // Sessions

  void _touchSession(int ts, {bool emit = true}) {
    final timeout = _options!.sessionTimeout.inMilliseconds;
    if (_sessionId.isEmpty || ts - _lastActivityMs > timeout) {
      _newSession(ts);
      if (emit) _emitIdentity();
      return;
    }
    if (ts > _lastActivityMs) _lastActivityMs = ts;
    if (_lastActivityMs - _persistedActivityMs >= sessionPersistStepMs) {
      _persistActivity();
    }
  }

  void _newSession(int ts) {
    _sessionId = _uuid();
    _lastActivityMs = ts;
    _state.set(StateKeys.sessionId, _sessionId);
    _persistActivity();
  }

  void _persistActivity() {
    if (_sink == null) return;
    _persistedActivityMs = _lastActivityMs;
    _state.set(StateKeys.sessionLastMs, _lastActivityMs);
  }

  // ---------------------------------------------------------------------
  // Events

  /// Queues a `track` record. [properties] follow docs/flutter-sdk.md
  /// section 3 (see `cleanProps`); super properties are merged in now
  /// (the event's own win), and the limits are applied (counted).
  void track(String name, [Map<String, Object?>? properties]) {
    _guard(() {
      if (_droppedByOptOut) return;
      final counts = <String, int>{};
      final p = properties == null ? null : cleanProps(properties, counts);
      _call(_TrackOp(name, p, counts, _ts(), _newId()));
    });
  }

  void _track(_TrackOp op) {
    if (_optedOut) return;
    final s = _state;
    if (op.name.isEmpty) {
      s.addDropped(FixReason.emptyName);
      _report(ArgumentError.value(op.name, 'name', 'must not be empty'),
          StackTrace.current);
      return;
    }
    _addCounts(op.counts);
    final name = limitName(op.name);
    _touchSession(op.ts);
    final merged = <String, Object?>{...?op.props};
    _superProps.forEach((k, v) => merged.putIfAbsent(k, () => v));
    final (p, cut) = limitProps(merged);
    final record = <String, Object?>{
      't': 'track',
      'id': op.id,
      'ts': op.ts,
      'n': name,
      'd': _distinctId,
      's': _sessionId,
      if (p.isNotEmpty) 'p': p,
    };
    if (!_sink!.enqueue(record)) return;
    if (cut || name.length != op.name.length) s.addDropped(DropReason.truncated);
    if (_tracked.hasListener) {
      _tracked.add(HachiTrackedEvent(
        name: name,
        properties: p,
        timestampMs: op.ts,
        distinctId: _distinctId,
        sessionId: _sessionId,
      ));
    }
  }

  /// Merged into every later `track` (overwriting same-named keys).
  void registerSuperProperties(Map<String, Object?> properties) =>
      _superCall(properties, once: false);

  /// Like [registerSuperProperties], but keys already registered keep their
  /// value.
  void registerSuperPropertiesOnce(Map<String, Object?> properties) =>
      _superCall(properties, once: true);

  void _superCall(Map<String, Object?> properties, {required bool once}) {
    _guard(() {
      if (_droppedByOptOut) return;
      final counts = <String, int>{};
      _call(_SuperOp(cleanProps(properties, counts), counts, once));
    });
  }

  void _registerSuper(_SuperOp op) {
    if (_optedOut) return;
    _addCounts(op.counts);
    var changed = false;
    op.props.forEach((k, v) {
      if (op.once && _superProps.containsKey(k)) return;
      _superProps[k] = v;
      changed = true;
    });
    if (changed) _state.set(StateKeys.superProps, Map.of(_superProps));
  }

  /// Removes one super property.
  void unregisterSuperProperty(String key) {
    _guard(() {
      if (_droppedByOptOut) return;
      _call(_UnregisterOp(key));
    });
  }

  void _unregisterSuper(String key) {
    if (_optedOut || _superProps.remove(key) == null) return;
    _state.set(StateKeys.superProps,
        _superProps.isEmpty ? null : Map.of(_superProps));
  }

  /// Current super properties (a copy).
  Map<String, Object?> get superProperties => Map.of(_superProps);

  void _peopleCall(String type, Map<String, Object?> properties) {
    _guard(() {
      if (_droppedByOptOut) return;
      final counts = <String, int>{};
      _call(_PeopleOp(
          type, cleanProps(properties, counts), null, counts, _ts(), _newId()));
    });
  }

  void _peopleUnset(List<String> keys) {
    _guard(() {
      if (_droppedByOptOut) return;
      _call(_PeopleOp('people_unset', null, List.of(keys), const {}, _ts(),
          _newId()));
    });
  }

  void _people(_PeopleOp op) {
    if (_optedOut) return;
    _addCounts(op.counts);
    final record = <String, Object?>{
      't': op.type,
      'id': op.id,
      'ts': op.ts,
      'd': _distinctId,
    };
    var cut = false;
    final props = op.props;
    if (props != null) {
      final (p, c) = limitProps(props);
      if (p.isEmpty) return; // the server needs a non-empty p
      record['p'] = p;
      cut = c;
    } else {
      if (op.keys!.isEmpty) return;
      record['k'] = op.keys;
    }
    if (_sink!.enqueue(record) && cut) {
      _state.addDropped(DropReason.truncated);
    }
  }

  // ---------------------------------------------------------------------
  // Opt-out

  /// Whether the user opted out. Before [init] finished: the last
  /// [optOut] / [optIn] call, else false.
  bool get isOptedOut => _ready ? _optedOut : (_pendingOptOut ?? false);

  /// Stops collecting and sending, persists the flag and (unless
  /// [HachiOptions.clearQueueOnOptOut] is false) deletes everything
  /// queued. Calls made while opted out are dropped, not counted. The
  /// Future completes once that is done; it never fails.
  Future<void> optOut() => _optCall(true);

  /// Persists the flag and resumes collecting and sending.
  Future<void> optIn() => _optCall(false);

  Future<void> _optCall(bool out) {
    final op = _OptOp(out);
    try {
      if (_ready) {
        op.apply(this);
      } else {
        _pendingOptOut = out;
        _pending.add(op);
      }
    } catch (e, st) {
      _report(e, st);
      if (!op.done.isCompleted) op.done.complete();
    }
    return op.done.future;
  }

  Future<void> _setOptOut(bool out) async {
    try {
      if (_closed || out == _optedOut) return;
      _optedOut = out;
      _state.set(StateKeys.optedOut, out);
      if (out) {
        await _sink!.stopSending(clear: _options!.clearQueueOnOptOut);
      } else {
        _sink!.startSending();
      }
      await _state.flush();
    } catch (e, st) {
      _report(e, st);
    }
  }

  // ---------------------------------------------------------------------
  // Helpers

  HachiState get _state => _sink!.state;

  bool get _droppedByOptOut => _ready ? _optedOut : _pendingOptOut == true;

  int _ts() => _ready ? _now() : systemNowMs();

  String _newId() => _ready ? _uuid() : uuidV4(_preInitRandom);

  String _uuid() => uuidV4(_random);

  void _call(_Op op) {
    if (_closed) return;
    if (_ready) {
      op.apply(this);
      return;
    }
    if (op.isRecord) {
      if (_pendingRecords >= maxPreInitRecords) {
        final i = _pending.indexWhere((o) => o.isRecord);
        _pending.removeAt(i);
        _pendingRecords--;
        _preInitDropped++;
      }
      _pendingRecords++;
    }
    _pending.add(op);
  }

  void _addCounts(Map<String, int> counts) {
    if (counts.isEmpty) return;
    final s = _state;
    counts.forEach(s.addDropped);
  }

  void _emitIdentity() {
    if (!_identity.isClosed && _identity.hasListener) _identity.add(identity);
  }

  void _guard(void Function() body) {
    try {
      body();
    } catch (e, st) {
      _report(e, st);
    }
  }

  void _report(Object e, StackTrace st) {
    final o = _options;
    if (o == null) return;
    _reportTo(o, e, st);
  }

  void _reportTo(HachiOptions o, Object e, StackTrace st) {
    if (o.debug) _log('error: $e');
    try {
      o.onError?.call(e, st);
    } catch (_) {}
  }

  void _log(String message) {
    // ignore: avoid_print
    print('[hachi] $message');
  }

  /// Encoded records of the memory sink (tests, web).
  List<String>? get debugMemoryRecords {
    final s = _sink;
    return s is MemorySink ? List.of(s.records) : null;
  }

  /// The disk sink, when there is one (tests).
  IoSink? get debugIoSink {
    final s = _sink;
    return s is IoSink ? s : null;
  }
}

/// Directory name for an api key: FNV-1a (32 bit) of its UTF-8 bytes, hex.
/// Stable across runs and platforms; not a secret.
String keyHash(String apiKey) {
  var h = 0x811c9dc5;
  for (final b in utf8.encode(apiKey)) {
    h ^= b;
    h = (h * 0x01000193) & 0xffffffff;
  }
  return h.toRadixString(16).padLeft(8, '0');
}

// -------------------------------------------------------------------------
// Calls, kept in order before init

sealed class _Op {
  bool get isRecord => false;
  void apply(HachiCore c);
}

final class _TrackOp extends _Op {
  _TrackOp(this.name, this.props, this.counts, this.ts, this.id);
  final String name;
  final Map<String, Object?>? props;
  final Map<String, int> counts;
  final int ts;
  final String id;

  @override
  bool get isRecord => true;

  @override
  void apply(HachiCore c) => c._track(this);
}

final class _IdentifyOp extends _Op {
  _IdentifyOp(this.distinctId, this.ts, this.id);
  final String distinctId;
  final int ts;
  final String id;

  @override
  void apply(HachiCore c) => c._identify(this);
}

final class _ResetOp extends _Op {
  _ResetOp(this.keepSuperProperties);
  final bool keepSuperProperties;

  @override
  void apply(HachiCore c) => c._reset(keepSuperProperties);
}

final class _SuperOp extends _Op {
  _SuperOp(this.props, this.counts, this.once);
  final Map<String, Object?> props;
  final Map<String, int> counts;
  final bool once;

  @override
  void apply(HachiCore c) => c._registerSuper(this);
}

final class _UnregisterOp extends _Op {
  _UnregisterOp(this.key);
  final String key;

  @override
  void apply(HachiCore c) => c._unregisterSuper(key);
}

final class _PeopleOp extends _Op {
  _PeopleOp(this.type, this.props, this.keys, this.counts, this.ts, this.id);
  final String type;
  final Map<String, Object?>? props;
  final List<String>? keys;
  final Map<String, int> counts;
  final int ts;
  final String id;

  @override
  bool get isRecord => true;

  @override
  void apply(HachiCore c) => c._people(this);
}

final class _OptOp extends _Op {
  _OptOp(this.out);
  final bool out;
  final done = Completer<void>();

  @override
  void apply(HachiCore c) {
    c._setOptOut(out).whenComplete(() {
      if (!done.isCompleted) done.complete();
    });
  }
}

class _People implements HachiPeople {
  _People(this._c);
  final HachiCore _c;

  @override
  void set(Map<String, Object?> properties) =>
      _c._peopleCall('people_set', properties);

  @override
  void setOnce(Map<String, Object?> properties) =>
      _c._peopleCall('people_set_once', properties);

  @override
  void unset(List<String> keys) => _c._peopleUnset(keys);
}
