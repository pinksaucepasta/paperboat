import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/core/reporting.dart';
import 'package:paperboat/state/errors.dart';
import 'package:paperboat/state/settings.dart';
import 'package:sentry_flutter/sentry_flutter.dart';

import 'fake_core.dart';
import 'harness.dart';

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

CoreState _state({
  bool signedIn = false,
  bool custom = false,
  bool allowed = false,
  bool toServer = false,
}) => CoreState(
  signedIn: signedIn,
  account: signedIn ? ada : null,
  vpn: VpnState.off,
  customServer: custom,
  reportsAllowed: allowed,
  reportsToServer: toServer,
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

  const ref = 'support_0b6f7c1e-3d2a-4c5b-9e8f-1a2b3c4d5e6f';
  const sentence =
      'Paperboat could not list your tunnels. Support reference: $ref.';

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
        PlatformException(code: 'server', message: sentence, details: ref),
      );
      errorText(
        PlatformException(code: 'network', message: 'Check the connection.'),
      );
      errorText(PlatformException(code: 'x', message: sentence, details: ''));
      errorText(
        PlatformException(code: 'x', message: sentence, details: 'not-a-ref'),
      );
      await Future<void>.delayed(const Duration(milliseconds: 200));
      await Sentry.close();
      expect(text, sentence);
      expect(sent, hasLength(1), reason: 'no core reference, no event');
      expect(sent.single.tags![referenceTag], ref);
    },
  );

  // An account on a server of its own sent its reports nowhere. The core sends them to that server; nothing leaves the
  // app itself, and it gets the type and the place only.
  test('with an own server every event goes to the core and none is sent', () {
    final core = FakeCore();
    final options = SentryFlutterOptions();
    configureReporting(
      options,
      dsn: 'https://key@tracker.example.test/1',
      release: 'dev-abc',
      toServer: (event) => reportToServer(core, event),
    );
    expect(options.dsn, isNot(contains('tracker.example.test')));
    expect(options.autoInitializeNativeSdk, isFalse);
    expect(options.beforeSend!(shown(ref), Hint()), isNull);
    expect(core.calls, ['reporting.event StateError null send 42 $ref']);
    expect(options.beforeSend!(shown(ref), Hint()), isNull);
    expect(core.calls, hasLength(1), reason: 'the same failure again');
  });

  // The app's own errors went to Paperboat before any sign-in, and from a phone with an account on another server.
  // The core decides (cli/appcore TestReportsOnlyWhileEveryAccountIsOnTheBuildsServer, with the crash of the last run);
  // the app sends nothing until it has said yes, and stops when it says no.
  for (final (name, state, to) in [
    (
      'Paperboat’s server',
      _state(signedIn: true, allowed: true),
      ReportsTo.paperboat,
    ),
    (
      'a server of its own',
      _state(signedIn: true, custom: true, toServer: true),
      ReportsTo.server,
    ),
    ('both', _state(signedIn: true), ReportsTo.nobody),
    ('not signed in', _state(), ReportsTo.nobody),
  ]) {
    testWidgets('error reports: $name', (tester) async {
      final core = FakeCore()..state = state;
      final gate = Completer<void>();
      core.initGate = gate;
      final models = await pumpApp(tester, core);
      expect(
        models.sendsReports,
        ReportsTo.nobody,
        reason: 'the core has not answered yet: a crash is not sent',
      );
      gate.complete();
      await settle(tester);
      expect(models.sendsReports, to);
      for (final next in ReportsTo.values) {
        core.emit(ReportsEvent(next));
        await settle(tester);
        expect(models.sendsReports, next);
      }
      models.settings.setErrorReports(false);
      await settle(tester);
      expect(
        models.sendsReports,
        ReportsTo.nobody,
        reason: 'the switch counts everywhere',
      );
    });
  }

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
