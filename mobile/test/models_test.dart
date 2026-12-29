import 'dart:math' as math;

import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/theme/app_theme.dart';
import 'package:paperboat/theme/space.dart';
import 'package:paperboat/ui/format.dart';

double _luminance(Color c) {
  double channel(double v) =>
      v <= 0.03928 ? v / 12.92 : math.pow((v + 0.055) / 1.055, 2.4).toDouble();
  return 0.2126 * channel(c.r) + 0.7152 * channel(c.g) + 0.0722 * channel(c.b);
}

double contrast(Color a, Color b) {
  final hi = math.max(_luminance(a), _luminance(b));
  final lo = math.min(_luminance(a), _luminance(b));
  return (hi + 0.05) / (lo + 0.05);
}

void main() {
  final now = DateTime(2026, 12, 15, 12);

  group('status words', () {
    Machine machine({
      bool online = false,
      String state = 'online',
      DateTime? seen,
    }) => Machine(
      id: 'm',
      alias: 'm',
      online: online,
      state: state,
      lastSeenAt: seen,
    );

    test('online is Connected', () {
      expect(machineStatus(machine(online: true), now), 'Connected');
    });

    test('offline with a last-seen time says how long ago', () {
      final seen = now.subtract(const Duration(hours: 3));
      expect(machineStatus(machine(seen: seen), now), 'Last seen 3 hours ago');
    });

    test('offline without a last-seen time is Offline', () {
      expect(machineStatus(machine(), now), 'Offline');
    });

    test('pending and revoked win over online', () {
      expect(
        machineStatus(machine(online: true, state: 'pending'), now),
        'Pending approval',
      );
      expect(machineStatus(machine(state: 'revoked'), now), 'Revoked');
    });

    test('relative time steps from minutes to months', () {
      expect(relativeTime(now, now), 'just now');
      expect(
        relativeTime(now.subtract(const Duration(minutes: 5)), now),
        '5 minutes ago',
      );
      expect(
        relativeTime(now.subtract(const Duration(days: 2)), now),
        '2 days ago',
      );
      expect(
        relativeTime(now.subtract(const Duration(days: 65)), now),
        '2 months ago',
      );
      expect(
        relativeTime(now.subtract(const Duration(days: 1)), now),
        'yesterday',
      );
      expect(untilText(now.add(const Duration(hours: 3)), now), 'in 3 hours');
    });
  });

  test('platform names match the console', () {
    expect(platformName('darwin'), 'macOS');
    expect(platformName('linux'), 'Linux');
    expect(platformName('windows'), 'Windows');
  });

  test('sizes read as KB, MB and GB, and nothing when unknown', () {
    expect(formatBytes(-1), '');
    expect(formatBytes(512), '512 B');
    expect(formatBytes(1536), '1.5 KB');
    expect(formatBytes(5 * 1024 * 1024), '5.0 MB');
  });

  group('events', () {
    test('a terminal event carries its handle, state and message', () {
      final e = CoreEvent.parse({
        'type': 'terminal',
        'handle': 'h1',
        'state': 'reconnecting',
        'message': 'timeout',
      });
      expect(e, isA<TerminalEvent>());
      final t = e! as TerminalEvent;
      expect(t.handle, 'h1');
      expect(t.phase, TerminalPhase.reconnecting);
      expect(t.message, 'timeout');
    });

    test('a transfer event becomes a transfer with progress', () {
      final e = CoreEvent.parse({
        'type': 'transfer',
        'transferId': 't1',
        'machineId': 'm1',
        'name': 'a.txt',
        'sent': 50,
        'size': 200,
        'state': 'sending',
      });
      final tr = (e! as TransferEvent).transfer;
      expect(tr.progress, 0.25);
      expect(tr.active, isTrue);
    });

    test('an unknown size is indeterminate', () {
      const tr = Transfer(id: 't', machineId: 'm', name: 'n');
      expect(tr.progress, isNull);
    });

    test('network, session and an unknown type', () {
      expect(
        (CoreEvent.parse({'type': 'network', 'online': false})! as NetworkEvent)
            .online,
        isFalse,
      );
      expect(
        (CoreEvent.parse({'type': 'session', 'message': 'Signed out.'})!
                as SessionEvent)
            .message,
        'Signed out.',
      );
      expect(CoreEvent.parse({'type': 'future'}), isNull);
    });

    test('a machine parses its address, name and permissions', () {
      final m = Machine.fromJson({
        'id': 'm1',
        'alias': 'nas',
        'online': true,
        'address': '100.127.0.5',
        'dnsName': 'nas.example.test',
        'canTerminal': true,
        'lastSeenAt': '2026-12-15T10:00:00Z',
      });
      expect(m.address, '100.127.0.5');
      expect(m.canTerminal, isTrue);
      expect(m.canReceiveFiles, isFalse);
      expect(m.lastSeenAt, isNotNull);
      expect(m.terminalWhy, Blocked.none);
    });

    test(
      'shared with you is another account’s machine, as the console decides',
      () {
        Machine machine({String ownerAccount = '', bool teamOwned = false}) =>
            Machine.fromJson({
              'id': 'm',
              'alias': 'm',
              'ownerAccount': ownerAccount,
              'teamOwned': teamOwned,
            });
        // Signed in as a1. My own machine, and my own machine shared into a team (the same row in Personal
        // and in the team: ownerAccount is mine, no team owns it), are mine.
        expect(machine(ownerAccount: 'a1').sharedWithYou('a1'), isFalse);
        expect(machine(ownerAccount: 'a2').sharedWithYou('a1'), isTrue);
        expect(
          machine(ownerAccount: 'a2', teamOwned: true).sharedWithYou('a1'),
          isFalse,
        ); // a team's machine is the team's, not shared with me
        expect(machine().sharedWithYou('a1'), isFalse); // owner not sent
        expect(machine(ownerAccount: 'a2').sharedWithYou(null), isFalse);
        expect(machine(ownerAccount: 'a2').ownerAccount, 'a2');
      },
    );

    test(
      'a machine parses its device type, the detected one and the choice',
      () {
        final chosen = Machine.fromJson({
          'id': 'm1',
          'alias': 'nas',
          'deviceType': 'raspberry-pi',
          'deviceTypeDetected': 'server',
          'deviceTypeOverride': 'raspberry-pi',
          'canManage': true,
        });
        expect(chosen.deviceType, 'raspberry-pi');
        expect(chosen.deviceTypeDetected, 'server');
        expect(chosen.deviceTypeOverride, 'raspberry-pi');
        expect(chosen.canManage, isTrue);
        final automatic = Machine.fromJson({
          'id': 'm2',
          'alias': 'pc',
          'deviceType': 'laptop',
          'deviceTypeDetected': 'laptop',
          'deviceTypeOverride': null,
        });
        expect(automatic.deviceType, 'laptop');
        expect(automatic.deviceTypeOverride, isNull); // Automatic
        expect(automatic.canManage, isFalse);
        final unknown = Machine.fromJson({'id': 'm3', 'alias': 'old'});
        expect(unknown.deviceType, '');
        expect(unknown.deviceTypeDetected, '');
        expect(unknown.deviceTypeOverride, isNull);
      },
    );

    test('a machine parses why it is blocked', () {
      final m = Machine.fromJson({
        'id': 'm3',
        'alias': 'desk',
        'online': true,
        'canTerminal': false,
        'canReceiveFiles': false,
        'terminalBlocked': 'not_allowed',
        'filesBlocked': 'starting',
      });
      expect(m.terminalBlocked, Blocked.notAllowed);
      expect(m.filesBlocked, Blocked.starting);
      expect(m.terminalWhy, Blocked.notAllowed);
      expect(m.filesWhy, Blocked.starting);
    });

    test(
      'an offline machine is offline first, an unknown block is starting',
      () {
        final offline = Machine.fromJson({
          'id': 'm',
          'alias': 'a',
          'online': false,
          'filesBlocked': 'not_allowed',
        });
        expect(offline.filesWhy, Blocked.offline);
        expect(offline.terminalReady, isFalse);
        final unknown = Machine.fromJson({
          'id': 'm',
          'alias': 'a',
          'online': true,
        });
        expect(unknown.filesWhy, Blocked.starting);
        expect(Blocked.parse('something_new'), Blocked.none);
      },
    );

    test('the list rows parse, and an empty url stays empty', () {
      final t = TunnelLink.fromJson({
        'id': 't',
        'name': 'api',
        'url': '',
        'target': 'localhost:80',
        'state': 'paused',
        'status': 'healthy',
        'machineId': 'm1',
        'access': 'people',
        'endsAt': '2026-12-20T10:00:00Z',
        'pausedByPlan': true,
      });
      expect(t.pausedByPlan, isTrue);
      expect(t.target, 'localhost:80');
      expect(t.url, '');
      expect(t.machineId, 'm1');
      expect(t.access, 'people');
      expect(t.endsAt, DateTime.utc(2026, 12, 20, 10));
      expect(t.state, 'paused');
      expect(t.status, 'healthy');
      final row = TerminalRow.fromJson({
        'id': 's',
        'name': 'n',
        'machineId': 'm1',
        'machine': 'nas',
        'state': 'running',
        'folder': '/home',
        'running': 'vim',
        'shared': true,
        'lastActiveAt': '2026-12-01T10:00:00Z',
      });
      expect(row.machine, 'nas');
      expect(row.running, 'vim');
      expect(row.shared, isTrue);
      expect(TerminalRow.fromJson({}).shared, isFalse);
    });
  });

  group('opening a machine in the browser', () {
    test('https once the certificate is installed, otherwise http', () {
      expect(
        browserUrl('3000.nas.example.test', certInstalled: true),
        'https://3000.nas.example.test',
      );
      expect(
        browserUrl('3000.nas.example.test', certInstalled: false),
        'http://3000.nas.example.test',
      );
      expect(
        browserUrl('3000.nas.example.test', certInstalled: null),
        'http://3000.nas.example.test',
      );
    });

    test('.dev and .app names are sent to https by Chrome', () {
      expect(forcedHttps('3000.nas.example.dev'), isTrue);
      expect(forcedHttps('3000.nas.example.app'), isTrue);
      expect(forcedHttps('3000.nas.example.test'), isFalse);
    });
  });

  group('why a machine cannot be used', () {
    final m = Machine.fromJson({'id': 'm', 'alias': 'desk', 'online': true});
    test('offline: bring it online', () {
      final t = blockedText(m, Blocked.offline, what: 'files');
      expect(t.title, 'desk is offline');
      expect(t.fix, contains('connect it to the internet'));
    });
    test('not allowed: an owner or admin changes the access rules', () {
      final t = blockedText(m, Blocked.notAllowed, what: 'files');
      expect(t.title, contains('send files'));
      expect(t.fix, contains('owner or admin'));
      expect(t.fix, contains('access rules'));
      expect(
        blockedText(m, Blocked.notAllowed, what: 'terminal').title,
        contains('open a terminal'),
      );
    });
    test('not allowed in a team: who grants it, under Machine access', () {
      const team = Workspace(id: 'w1', name: 'Acme', kind: 'team');
      final t = blockedText(
        m,
        Blocked.notAllowed,
        what: 'terminal',
        workspace: team,
      );
      expect(
        t.title,
        'Acme has not given you access to open a terminal on desk',
      );
      expect(
        t.fix,
        'An owner or admin of Acme gives members access under Machine access '
        'on the Team page in the console.',
      );
    });
    test(
      'not allowed in a personal workspace: the access rules, in Access',
      () {
        const mine = Workspace(id: 'w0', name: 'Personal');
        final t = blockedText(
          m,
          Blocked.notAllowed,
          what: 'files',
          workspace: mine,
        );
        expect(t.title, contains('access rules'));
        expect(t.title, contains('send files to desk'));
        expect(t.fix, contains('under Access'));
        expect(t.fix, contains('policy file'));
      },
    );
    test('starting: again in a moment', () {
      final t = blockedText(m, Blocked.starting, what: 'files');
      expect(t.title, 'Paperboat is starting on desk');
      expect(t.fix, contains('Try again in a moment.'));
    });
  });

  group('contrast (WCAG AA, 4.5:1 for text)', () {
    for (final brightness in Brightness.values) {
      final cs = brandScheme(brightness);
      test('${brightness.name}: the generated scheme keeps text readable', () {
        expect(contrast(cs.onSurface, cs.surface), greaterThan(4.5));
        expect(contrast(cs.onSurfaceVariant, cs.surface), greaterThan(4.5));
        expect(
          contrast(cs.onSurfaceVariant, cs.surfaceContainerHighest),
          greaterThan(4.5),
        );
        expect(contrast(cs.primary, cs.surface), greaterThan(4.5));
        expect(contrast(cs.error, cs.surface), greaterThan(4.5));
        expect(contrast(cs.onPrimary, cs.primary), greaterThan(4.5));
        expect(
          contrast(cs.onPrimaryContainer, cs.primaryContainer),
          greaterThan(4.5),
        );
        expect(
          contrast(cs.onErrorContainer, cs.errorContainer),
          greaterThan(4.5),
        );
        expect(contrast(cs.success, cs.surface), greaterThan(4.5));
        expect(contrast(cs.warning, cs.surface), greaterThan(4.5));
      });
    }
  });
}
