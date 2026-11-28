import 'dart:async';
import 'dart:collection';
import 'dart:convert';
import 'dart:io';
import 'dart:math';

import '../queue/queue.dart';
import '../transport/transport.dart';

/// Persistent key-value state (`state.json`, or memory on the web).
abstract interface class HachiState {
  Object? operator [](String key);
  void set(String key, Object? value);
  void addDropped(String reason, [int n = 1]);
  Map<String, int> get dropped;

  /// True when `state.json` existed but was unreadable and was rebuilt.
  bool get wasReset;
  Future<void> flush();
}

/// Where records go: the disk queue + sender, or memory.
abstract interface class RecordSink {
  HachiState get state;

  /// Synchronous, no I/O, never throws. False when the record was dropped.
  bool enqueue(Map<String, Object?> record);

  /// Seal and send; completes after the attempt.
  Future<void> flush();

  /// App went to the background: seal (sending follows from the seal).
  Future<void> seal();

  /// App came back: send what is queued, skipping the back-off.
  Future<void> foreground();

  /// Stop sending; delete everything queued when [clear].
  Future<void> stopSending({required bool clear});

  /// Start (or resume) sending.
  void startSending();

  Future<void> close();
}

class _StoreState implements HachiState {
  _StoreState(this._s);
  final StateStore _s;

  @override
  Object? operator [](String key) => _s[key];

  @override
  void set(String key, Object? value) => _s.set(key, value);

  @override
  void addDropped(String reason, [int n = 1]) => _s.addDropped(reason, n);

  @override
  Map<String, int> get dropped => _s.dropped;

  @override
  bool get wasReset => _s.wasReset;

  @override
  Future<void> flush() => _s.flush();
}

/// [SegmentQueue] + [Sender]. The sender exists only while sending is on.
class IoSink implements RecordSink {
  IoSink(this.queue, this._newSender) : state = _StoreState(queue.state);

  final SegmentQueue queue;
  final Sender Function() _newSender;

  @override
  final HachiState state;

  Sender? _sender;
  Future<void> _stopped = Future<void>.value();

  Sender? get sender => _sender;

  @override
  bool enqueue(Map<String, Object?> record) => queue.enqueue(record);

  @override
  Future<void> flush() => _sender?.flush() ?? queue.seal();

  @override
  Future<void> seal() => queue.seal();

  @override
  Future<void> foreground() => _sender?.foreground() ?? Future<void>.value();

  @override
  Future<void> stopSending({required bool clear}) async {
    final s = _sender;
    _sender = null;
    if (s != null) _stopped = s.close(); // detaches onSealed synchronously
    if (clear) await queue.clear();
    await _stopped;
  }

  @override
  void startSending() {
    if (_sender != null) return;
    // A sender closed by stopSending may still finish its request; the new
    // one starts after it so two requests never overlap.
    final s = _sender = _newSender();
    unawaited(_stopped.then((_) => s.foreground()));
  }

  @override
  Future<void> close() async {
    final s = _sender;
    _sender = null;
    await s?.close();
    await _stopped;
    await queue.close();
  }
}

class _MemoryState implements HachiState {
  final _values = <String, Object?>{};

  @override
  Object? operator [](String key) => _values[key];

  @override
  void set(String key, Object? value) =>
      value == null ? _values.remove(key) : _values[key] = value;

  @override
  void addDropped(String reason, [int n = 1]) {
    if (n <= 0) return;
    final d = dropped;
    d[reason] = (d[reason] ?? 0) + n;
    _values[StateStore.droppedKey] = d;
  }

  @override
  Map<String, int> get dropped {
    final raw = _values[StateStore.droppedKey];
    return raw is Map<String, int> ? Map.of(raw) : <String, int>{};
  }

  @override
  bool get wasReset => false;

  @override
  Future<void> flush() => Future<void>.value();
}

/// Memory only (web, or when the storage directory cannot be opened):
/// nothing is persisted and nothing is sent. Keeps the newest [capacity]
/// encoded records so the order can still be inspected.
class MemorySink implements RecordSink {
  MemorySink({this.capacity = 1000});

  final int capacity;
  final records = ListQueue<String>();

  @override
  final HachiState state = _MemoryState();

  @override
  bool enqueue(Map<String, Object?> record) {
    final String line;
    try {
      line = jsonEncode(record);
    } catch (_) {
      state.addDropped(DropReason.encodeError);
      return false;
    }
    records.add(line);
    if (records.length > capacity) {
      records.removeFirst();
      state.addDropped(DropReason.bufferOverflow);
    }
    return true;
  }

  @override
  Future<void> flush() => Future<void>.value();

  @override
  Future<void> seal() => Future<void>.value();

  @override
  Future<void> foreground() => Future<void>.value();

  @override
  Future<void> stopSending({required bool clear}) async {
    if (clear) records.clear();
  }

  @override
  void startSending() {}

  @override
  Future<void> close() => Future<void>.value();
}

/// Opens the disk sink under [root].
Future<IoSink> openIoSink(
  String root, {
  required ContextProvider context,
  required QueueConfig queueConfig,
  required SenderConfig senderConfig,
  required NowMs now,
  required TimerFactory timer,
  required Random random,
  HttpClient Function()? httpClient,
  void Function(Segment, Outcome)? onOutcome,
}) async {
  final q = await SegmentQueue.open(
    root,
    context: context,
    config: queueConfig,
    now: now,
    timer: timer,
    random: random,
  );
  return IoSink(
    q,
    () => Sender(q, senderConfig,
        httpClient: httpClient, now: now, timer: timer, random: random)
      ..onOutcome = onOutcome,
  );
}
