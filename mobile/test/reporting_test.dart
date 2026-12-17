import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/reporting.dart';
import 'package:paperboat/state/errors.dart';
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

SentryEvent shown(String reference) =>
    failure()..tags = {referenceTag: reference};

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

  const ref = 'support_0b6f7c1e-3d2a-4c5b-9e8f-1a2b3c4d5e6f';
  const sentence =
      'Paperboat could not list your previews. Support reference: $ref.';

  test('the reference the user read is found in the shown sentence only', () {
    expect(shownReference(sentence), ref);
    expect(shownReference('Opening the terminal failed. Try again.'), isNull);
  });

  test('distinct failures from one place each keep their own reference', () {
    final filter = ReportFilter();
    final a = filter(shown(ref), Hint());
    final b = filter(
      shown('support_11111111-2222-4333-8444-555555555555'),
      Hint(),
    );
    expect(a!.tags![referenceTag], ref);
    expect(b, isNotNull);
    expect(filter(shown(ref), Hint()), isNull, reason: 'same ref');
  });

  test(
    'showing a failure reports it with the reference the user saw',
    () async {
      final sent = <SentryEvent>[];
      await Sentry.init((o) {
        o.dsn = 'https://key@example.test/1';
        o.beforeSend = (event, hint) {
          sent.add(event);
          return null;
        };
      });
      final text = errorText(
        PlatformException(code: 'server', message: sentence),
      );
      errorText(
        PlatformException(code: 'network', message: 'Check the connection.'),
      );
      await Future<void>.delayed(const Duration(milliseconds: 200));
      await Sentry.close();
      expect(text, sentence);
      expect(sent, hasLength(1), reason: 'no reference shown, no event');
      expect(sent.single.tags![referenceTag], ref);
    },
  );
}
