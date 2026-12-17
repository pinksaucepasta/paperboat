import 'package:sentry_flutter/sentry_flutter.dart';

/// What the app sends to GlitchTip (project "mobile"), and how much.
///
/// Nothing a user typed, received or named leaves the device: exception messages (they can hold file names, machine
/// names or terminal text), breadcrumbs, request data, the user and the device's name are removed; only the
/// exception type and its stack frames stay. Each distinct error is sent once per process, and at most
/// [maxEvents] events in all, so a failure that repeats in a loop is one event and a crash is one event (the same
/// rule as the Go core: cli/internal/errorreport floods, cli/mobile Core.report streaks).
class ReportFilter {
  ReportFilter({this.maxEvents = 10});

  final int maxEvents;
  final _sent = <String>{};

  SentryEvent? call(SentryEvent event, Hint hint) {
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

// The core's sentence ends "Support reference: support_<uuid>." (mobile/CONTRACT.md §1; shared/supportref).
final _shownReference = RegExp(
  r'Support reference: (support_[0-9a-f-]{36})\.\s*$',
);

/// The reference in a sentence the user is shown, null when the sentence has none (the user caused it).
String? shownReference(String message) =>
    _shownReference.firstMatch(message)?.group(1);

/// Reports [error] (type and stack only: [ReportFilter] removes its text) under the reference its sentence shows,
/// so this event and the core's report and the server's record are found by the one reference the user read.
void reportShown(Object error, String message) {
  final reference = shownReference(message);
  if (reference == null) return;
  Sentry.captureException(
    error,
    withScope: (scope) => scope.setTag(referenceTag, reference),
  );
}

/// Sentry options for the app: errors only (no traces, screenshots, view trees or breadcrumbs), scrubbed and
/// budgeted by [ReportFilter]. An empty [dsn] turns reporting off (local builds).
void configureReporting(
  SentryFlutterOptions options, {
  required String dsn,
  required String release,
}) {
  options
    ..dsn = dsn
    ..release = release.isEmpty ? null : release
    ..sendDefaultPii = false
    ..tracesSampleRate = 0
    ..attachScreenshot = false
    ..attachViewHierarchy = false
    ..maxBreadcrumbs = 0
    ..enableAutoNativeBreadcrumbs = false
    ..beforeSend = ReportFilter().call;
}
