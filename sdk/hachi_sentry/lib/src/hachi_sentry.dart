import 'dart:async';

import 'package:sentry_flutter/sentry_flutter.dart';

/// Sentry tag carrying the hachi session id.
const hachiSessionTag = 'hachi.session_id';

/// Returns the current id, or an empty string when there is none yet.
typedef HachiIdGetter = String Function();

/// Puts the hachi user and session on the global Sentry scope and keeps them
/// there. Has no dependency on `hachi_flutter`: the app passes the ids in.
abstract final class HachiSentry {
  static StreamSubscription<Object?>? _changes;
  static HachiIdGetter? _userId;
  static HachiIdGetter? _sessionId;

  /// Call after `SentryFlutter.init` and `Hachi.init`:
  ///
  /// ```dart
  /// await HachiSentry.install(
  ///   userId: () => Hachi.distinctId,
  ///   sessionId: () => Hachi.sessionId,
  ///   changes: Hachi.identityChanges,
  /// );
  /// ```
  ///
  /// Sets the Sentry `user.id` to [userId] (other user fields kept) and the
  /// tag [hachiSessionTag] to [sessionId], and applies them again on every
  /// event of [changes] (identify, reset, new session). Calling it again
  /// replaces the previous install.
  static Future<void> install({
    required HachiIdGetter userId,
    required HachiIdGetter sessionId,
    Stream<Object?>? changes,
  }) async {
    await uninstall();
    _userId = userId;
    _sessionId = sessionId;
    _changes = changes?.listen((_) => unawaited(_apply()));
    await _apply();
  }

  /// Stops following the ids. What is already on the scope stays.
  static Future<void> uninstall() async {
    await _changes?.cancel();
    _changes = null;
    _userId = _sessionId = null;
  }

  /// Records one analytics event as a Sentry breadcrumb (category
  /// `hachi.track`), e.g.
  /// `Hachi.trackedEvents.listen((e) => HachiSentry.breadcrumb(e.name, e.properties, e.timestampMs))`.
  static Future<void> breadcrumb(
      String name, Map<String, Object?> properties, int timestampMs) async {
    try {
      await Sentry.addBreadcrumb(
          trackBreadcrumb(name, properties, timestampMs));
    } catch (_) {}
  }

  static Future<void> _apply() async {
    final u = _userId, s = _sessionId;
    if (u == null || s == null) return;
    try {
      await Sentry.configureScope((scope) => applyHachiIds(scope, u(), s()));
    } catch (_) {}
  }
}

/// Sets `user.id` (other user fields kept) and [hachiSessionTag] on
/// [scope]. Does nothing for an empty [userId] (before `Hachi.init`).
Future<void> applyHachiIds(Scope scope, String userId, String sessionId) async {
  if (userId.isEmpty) return;
  final user = scope.user;
  if (user?.id != userId) {
    await scope.setUser((user ?? SentryUser())..id = userId);
  }
  if (sessionId.isNotEmpty) {
    await scope.setTag(hachiSessionTag, sessionId);
  }
}

/// The breadcrumb recorded for one analytics event.
Breadcrumb trackBreadcrumb(
        String name, Map<String, Object?> properties, int timestampMs) =>
    Breadcrumb(
      category: 'hachi.track',
      message: name,
      data: properties.isEmpty ? null : properties,
      timestamp: DateTime.fromMillisecondsSinceEpoch(timestampMs, isUtc: true),
    );

/// The same without global state: add it with
/// `options.addEventProcessor(HachiSentryEventProcessor(userId: …, sessionId: …))`
/// inside `SentryFlutter.init`. Every event gets `user.id` = [userId] (unless
/// the event already has a user id) and [hachiSessionTag] (unless already
/// tagged).
class HachiSentryEventProcessor implements EventProcessor {
  HachiSentryEventProcessor({
    required HachiIdGetter userId,
    required HachiIdGetter sessionId,
  })  : _userId = userId,
        _sessionId = sessionId;

  final HachiIdGetter _userId;
  final HachiIdGetter _sessionId;

  @override
  SentryEvent? apply(SentryEvent event, Hint hint) {
    final id = _userId();
    if (id.isNotEmpty) {
      final user = event.user;
      if (user == null) {
        event.user = SentryUser(id: id);
      } else if (user.id == null || user.id!.isEmpty) {
        user.id = id;
      }
    }
    final sid = _sessionId();
    final tags = event.tags;
    if (sid.isNotEmpty && tags?[hachiSessionTag] == null) {
      event.tags = {...?tags, hachiSessionTag: sid};
    }
    return event;
  }
}
