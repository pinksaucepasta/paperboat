import 'dart:math' as math;

import 'package:flutter/painting.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/theme/tokens.dart';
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
      expect(machineStatus(machine(seen: seen), now), 'Last seen 3 h ago');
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
        '5 min ago',
      );
      expect(
        relativeTime(now.subtract(const Duration(days: 2)), now),
        '2 d ago',
      );
      expect(
        relativeTime(now.subtract(const Duration(days: 65)), now),
        '2 mo ago',
      );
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
    });
  });

  group('contrast (WCAG AA, 4.5:1 for text)', () {
    for (final entry in {'light': Tokens.light, 'dark': Tokens.dark}.entries) {
      final t = entry.value;
      test('${entry.key}: body, muted, blue and red text', () {
        expect(contrast(t.foreground, t.background), greaterThan(4.5));
        expect(contrast(t.mutedForeground, t.background), greaterThan(4.5));
        expect(contrast(t.mutedForeground, t.surface), greaterThan(4.5));
        expect(contrast(t.brandInk, t.background), greaterThan(4.5));
        expect(contrast(t.destructive, t.background), greaterThan(4.5));
        expect(contrast(t.primaryForeground, Tokens.brand), greaterThan(4.5));
      });
    }

    test('white on the brand blue where the sign-in text sits', () {
      expect(contrast(const Color(0xFFFFFFFF), Tokens.brand), greaterThan(4.5));
      expect(
        contrast(const Color(0xFFFFFFFF), Tokens.brandTo),
        greaterThan(4.5),
      );
    });
  });
}
