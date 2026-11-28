import 'dart:async';

import 'package:hachi_flutter/hachi_flutter.dart';
import 'package:sentry_flutter/sentry_flutter.dart';

/// Sentry tag carrying the hachi session id.
const hachiSessionTag = 'hachi.session_id';

/// Puts the hachi identity on the global Sentry scope and keeps it there.
abstract final class HachiSentry {
  static StreamSubscription<HachiIdentity>? _identity;
  static StreamSubscription<HachiTrackedEvent>? _tracks;

  /// Call after `SentryFlutter.init` and `Hachi.init`. Sets the Sentry
  /// `user.id` to `Hachi.distinctId` and the tag [hachiSessionTag], and
  /// updates both on every identify, reset and new session. With
  /// [breadcrumbs] every `Hachi.track` also becomes a Sentry breadcrumb.
  /// Calling it again replaces the previous install.
  static Future<void> install({bool breadcrumbs = false}) async {
    await uninstall();
    _identity = Hachi.identityChanges.listen((i) => unawaited(_apply(i)));
    if (breadcrumbs) {
      _tracks = Hachi.trackedEvents.listen(
          (e) => unawaited(Sentry.addBreadcrumb(trackBreadcrumb(e))));
    }
    await _apply(Hachi.identity);
  }

  /// Stops following hachi. What is already on the scope stays.
  static Future<void> uninstall() async {
    await _identity?.cancel();
    await _tracks?.cancel();
    _identity = _tracks = null;
  }

  static Future<void> _apply(HachiIdentity i) async {
    try {
      await Sentry.configureScope((scope) => applyHachiIdentity(scope, i));
    } catch (_) {}
  }
}

/// Sets `user.id` (other user fields kept) and [hachiSessionTag] on
/// [scope]. Does nothing for an empty identity (before `Hachi.init`).
Future<void> applyHachiIdentity(Scope scope, HachiIdentity identity) async {
  if (identity.distinctId.isEmpty) return;
  final user = scope.user;
  if (user?.id != identity.distinctId) {
    await scope.setUser((user ?? SentryUser())..id = identity.distinctId);
  }
  if (identity.sessionId.isNotEmpty) {
    await scope.setTag(hachiSessionTag, identity.sessionId);
  }
}

/// The breadcrumb recorded for a tracked event.
Breadcrumb trackBreadcrumb(HachiTrackedEvent e) => Breadcrumb(
      category: 'hachi.track',
      message: e.name,
      data: e.properties.isEmpty ? null : e.properties,
      timestamp: DateTime.fromMillisecondsSinceEpoch(e.timestampMs, isUtc: true),
    );

/// The same without global state: add it with
/// `options.addEventProcessor(HachiSentryEventProcessor())` inside
/// `SentryFlutter.init`. Every event gets `user.id` = the hachi distinct id
/// (unless the event already has a user id) and [hachiSessionTag] (unless
/// already tagged).
class HachiSentryEventProcessor implements EventProcessor {
  HachiSentryEventProcessor({
    String Function()? distinctId,
    String Function()? sessionId,
  })  : _distinctId = distinctId ?? (() => Hachi.distinctId),
        _sessionId = sessionId ?? (() => Hachi.sessionId);

  final String Function() _distinctId;
  final String Function() _sessionId;

  @override
  SentryEvent? apply(SentryEvent event, Hint hint) {
    final id = _distinctId();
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
