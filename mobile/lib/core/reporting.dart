import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';
import 'package:sentry_flutter/sentry_flutter.dart';

import 'core.dart' show Core;
import 'models.dart' show ReportsTo;

/// What the app sends to GlitchTip (project "mobile") or to the account's own server, and how much.
///
/// Nothing a user typed, received or named leaves the device: exception messages (they can hold file names, machine
/// names or terminal text), breadcrumbs, request data, the user and the device's name are removed; only the
/// exception type and its stack frames stay. Each distinct error is sent once per process, and at most
/// [maxEvents] events in all, so a failure that repeats in a loop is one event and a crash is one event (the same
/// rule as the Go core: cli/internal/errorreport floods, cli/mobile Core.report streaks).
/// Nothing is sent while [enabled] says no: the Settings switch, read for each event, so an event raised just as the
/// switch went off is dropped too.
class ReportFilter {
  ReportFilter({this.maxEvents = 10, this.enabled = _always});

  final int maxEvents;
  final bool Function() enabled;
  final _sent = <String>{};

  static bool _always() => true;

  SentryEvent? call(SentryEvent event, Hint hint) {
    if (!enabled()) return null;
    final key = '${fingerprint(event)}|${event.tags?[referenceTag]}';
    if (_sent.length >= maxEvents || !_sent.add(key)) return null;
    return scrub(event);
  }

  /// Exception types and the top frames: the same error thrown from the same place is the same key.
  static String fingerprint(SentryEvent event) {
    final parts = <String>[];
    for (final exception in event.exceptions ?? const <SentryException>[]) {
      parts.add(exception.type ?? '?');
      final frames = exception.stackTrace?.frames ?? const <SentryStackFrame>[];
      for (final frame in frames.reversed.take(3)) {
        parts.add('${frame.function}:${frame.lineNo}:${frame.instructionAddr}');
      }
    }
    if (parts.isEmpty) parts.add('message');
    return parts.join('|');
  }

  static SentryEvent scrub(SentryEvent event) {
    event.message = null;
    event.breadcrumbs = null;
    event.request = null;
    event.user = null;
    event.contexts.device?.name = null;
    for (final exception in event.exceptions ?? const <SentryException>[]) {
      exception.value = null;
    }
    return event;
  }
}

/// The tag every event about a failure the user saw carries: the support reference shown in the sentence.
const referenceTag = 'support_reference';

final _supportReference = RegExp(
  r'^support_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$',
);

/// Reports [error] (type and stack only: [ReportFilter] removes its text) under the reference the core sent with it
/// (PlatformException.details), so this event, the core's report and the server's record are found by the one
/// reference the user read. A failure the user caused has none and sends no event.
void reportShown(PlatformException error) {
  final reference = error.details;
  // Only the core's reference (shared/supportref's shape): another plugin's string details are no reference.
  if (reference is! String || !_supportReference.hasMatch(reference)) return;
  Sentry.captureException(
    error,
    withScope: (scope) => scope.setTag(referenceTag, reference),
  );
}

/// Sentry options for the app: errors only (no traces, screenshots, view trees or breadcrumbs), scrubbed and
/// budgeted by [ReportFilter], and only while [enabled]. An empty [dsn] turns reporting off (local builds).
/// With [toServer] every event is handed to it and none is sent from here: Sentry only catches the errors then, with an
/// address that does not exist and without its native Android SDK, which sends by itself.
void configureReporting(
  SentryFlutterOptions options, {
  required String dsn,
  required String release,
  bool Function() enabled = ReportFilter._always,
  void Function(SentryEvent event)? toServer,
}) {
  final filter = ReportFilter(enabled: enabled);
  options
    ..dsn = toServer == null ? dsn : 'https://none@reports.invalid/1'
    ..autoInitializeNativeSdk = toServer == null
    ..release = release.isEmpty ? null : release
    ..sendDefaultPii = false
    ..tracesSampleRate = 0
    ..attachScreenshot = false
    ..attachViewHierarchy = false
    ..maxBreadcrumbs = 0
    ..enableAutoNativeBreadcrumbs = false
    ..beforeSend = toServer == null
        ? filter.call
        : (event, hint) {
            final kept = filter(event, hint);
            if (kept != null) toServer(kept);
            return null;
          };
}

/// Hands [event] to the core for the account's own server: the error's type and the place it was thrown.
void reportToServer(Core core, SentryEvent event) {
  final exception = event.exceptions?.firstOrNull;
  if (exception == null) return;
  final frame = exception.stackTrace?.frames.lastOrNull;
  unawaited(
    core
        .reportError(
          type: exception.type ?? 'error',
          file: frame?.absPath ?? frame?.fileName,
          function: frame?.function,
          line: frame?.lineNo,
          reference: event.tags?[referenceTag],
        )
        .catchError((Object _) {}),
  );
}

/// Keeps the app's reporting in step with [to] (the core's decision and the Settings switch), checked now and whenever
/// [changes] notifies: Sentry is started for the place the reports go, and closed when that changes, which also stops
/// the native Android SDK and drops what it queued. Tailscale has the same switch (SettingsView.kt).
Future<void> followReporting({
  required String dsn,
  required String release,
  required ReportsTo Function() to,
  required void Function(SentryEvent event) toServer,
  required Listenable changes,
}) async {
  ReportsTo target() => dsn.isEmpty ? ReportsTo.nobody : to();
  var wanted = target();
  var started = ReportsTo.nobody;
  Future<void> apply() async {
    final next = wanted;
    if (next == started && next != ReportsTo.nobody) return;
    await Sentry.close();
    started = next;
    if (next == ReportsTo.nobody) return;
    await SentryFlutter.init(
      (options) => configureReporting(
        options,
        dsn: dsn,
        release: release,
        // Asked for each event: one caught for one place never goes to another.
        enabled: () => target() == next,
        toServer: next == ReportsTo.server ? toServer : null,
      ),
    );
  }

  // One after the other: a start during a close that is not done would find Sentry still on, and stay off.
  var last = apply();
  changes.addListener(() {
    final next = target();
    if (next == wanted) return;
    wanted = next;
    unawaited(last = last.whenComplete(apply));
  });
  await last;
}
