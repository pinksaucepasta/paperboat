import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/reporting.dart';
import 'package:paperboat/state/settings.dart';
import 'package:sentry_flutter/sentry_flutter.dart';

SentryEvent failure({String type = 'StateError', SentryLevel? level}) =>
    SentryEvent(
      level: level,
      message: SentryMessage('opened /storage/emulated/0/Download/secret.pdf'),
      exceptions: [
        SentryException(
          type: type,
          value: 'terminal text: rm -rf ~',
          stackTrace: SentryStackTrace(
            frames: [SentryStackFrame(function: 'send', lineNo: 42)],
          ),
        ),
      ],
      breadcrumbs: [Breadcrumb(message: 'machine homelab')],
      user: SentryUser(id: 'usr_1'),
    );

void main() {
  test('a failure repeated in a loop is one event', () {
    final filter = ReportFilter();
    final sent = [for (var i = 0; i < 5; i++) filter(failure(), Hint())]
        .whereType<SentryEvent>();
    expect(sent, hasLength(1));
  });

  test(
    'a crash is one event, with nothing the user typed, received or named',
    () {
      final filter = ReportFilter();
      final crash = filter(failure(level: SentryLevel.fatal), Hint());
      expect(crash, isNotNull);
      expect(crash!.exceptions!.single.type, 'StateError');
      expect(crash.exceptions!.single.value, isNull);
      expect(crash.message, isNull);
      expect(crash.breadcrumbs, isNull);
      expect(crash.user, isNull);
      expect(
        filter(failure(level: SentryLevel.fatal), Hint()),
        isNull,
        reason: 'the same crash again',
      );
    },
  );

  test('distinct errors stop at the budget', () {
    final filter = ReportFilter(maxEvents: 3);
    final sent = [
      for (var i = 0; i < 10; i++) filter(failure(type: 'Error$i'), Hint()),
    ].whereType<SentryEvent>();
    expect(sent, hasLength(3));
  });

  test('reporting is errors only, filtered, and off without a DSN', () {
    final options = SentryFlutterOptions();
    configureReporting(options, dsn: '', release: 'dev-abc');
    expect(options.dsn, isEmpty);
    expect(options.release, 'dev-abc');
    expect(options.sendDefaultPii, isFalse);
    expect(options.tracesSampleRate, 0);
    expect(options.maxBreadcrumbs, 0);
    expect(options.attachScreenshot, isFalse);
    expect(options.beforeSend, isNotNull);
  });

  // Error reports were always on in release builds, with no way to turn them off.
  test(
    'nothing is sent while the switch is off, and the choice is kept',
    () async {
      final store = MemorySettingsStore();
      final settings = await Settings.load(store);
      expect(settings.errorReports, isTrue, reason: 'on by default');
      final filter = ReportFilter(enabled: () => settings.errorReports);
      settings.setErrorReports(false);
      expect(filter(failure(), Hint()), isNull);
      expect((await Settings.load(store)).errorReports, isFalse);
      settings.setErrorReports(true);
      expect(filter(failure(), Hint()), isNotNull);
    },
  );
}
