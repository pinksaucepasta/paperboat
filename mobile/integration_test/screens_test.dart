import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:integration_test/integration_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/app.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/app_models.dart';
import 'package:paperboat/state/settings.dart';

import '../test/fake_core.dart';
import '../test/harness.dart' show placeholderTerminal;

/// Runs the redesigned screens on a real emulator, in light, dark and wallpaper colours, with the fake core, and takes a screenshot
/// of each (`flutter drive --driver=test_driver/integration_test.dart`). The CI job uploads them.
void main() {
  final binding = IntegrationTestWidgetsFlutterBinding.ensureInitialized();

  // Name, theme mode, and whether the colours come from the wallpaper (Material You) instead of the brand blue.
  for (final (theme, mode, wallpaper) in [
    ('light', 'light', false),
    ('dark', 'dark', false),
    ('wallpaper-light', 'light', true),
    ('wallpaper-dark', 'dark', true),
  ]) {
    testWidgets('screens in $theme', (tester) async {
      var converted = false; // the surface is converted once per test
      Future<void> settle() async {
        for (var i = 0; i < 8; i++) {
          await tester.pump(const Duration(milliseconds: 100));
        }
      }

      Future<AppModels> boot(
        FakeCore core, {
        Map<String, String> stored = const {},
      }) async {
        final models = AppModels(
          core: core,
          settings: await Settings.load(
            MemorySettingsStore({
              'themeMode': mode,
              'dynamicColor': wallpaper ? 'on' : 'off',
              'vpnExplained': 'yes',
              ...stored,
            }),
          ),
          serverUrl: 'https://server.example.test',
          terminalView: placeholderTerminal,
        );
        await tester.pumpWidget(PaperboatApp(key: UniqueKey(), models: models));
        await settle();
        return models;
      }

      Future<void> shot(String name) async {
        await settle();
        if (!converted) {
          await binding.convertFlutterSurfaceToImage();
          converted = true;
          await tester.pump();
        }
        await binding.takeScreenshot('$theme-$name');
      }

      Future<void> tap(Finder finder) async {
        await tester.tap(finder.first);
        await settle();
      }

      Future<void> openDrawer() => tap(find.byTooltip('Open navigation menu'));
      Future<void> goTo(String label) async {
        await openDrawer();
        await tap(
          find.descendant(of: find.byType(Drawer), matching: find.text(label)),
        );
      }

      FakeCore signedOut() =>
          FakeCore()
            ..state = const CoreState(signedIn: false, vpn: VpnState.off);
      FakeCore home() {
        final core = FakeCore();
        core.onMachines = () async => MachineList([nas, laptop, desk, pi]);
        core.terminals = [
          TerminalRow(
            id: 'work',
            name: 'work',
            machineId: 'm1',
            machine: 'nas',
            state: 'running',
            folder: '/home/ada/projects',
            running: 'vim notes.md',
            lastActiveAt: DateTime.now().subtract(const Duration(minutes: 4)),
          ),
          const TerminalRow(
            id: 'logs',
            name: 'logs',
            machineId: 'm1',
            machine: 'nas',
            state: 'running',
            folder: '/var/log',
          ),
          TerminalRow(
            id: 'old',
            name: 'build',
            machineId: 'm2',
            machine: 'laptop',
            state: 'closed',
            folder: '/home/ada/app',
            lastActiveAt: DateTime.now().subtract(const Duration(days: 2)),
          ),
        ];
        core.previews = [
          const PreviewLink(
            id: 'p1',
            url: 'https://3000-nas.preview.example.test',
            target: 'localhost:3000',
            state: 'active',
            machineId: 'm1',
          ),
        ];
        core.tunnels = [
          const TunnelLink(
            id: 't1',
            name: 'api',
            url: 'https://api.tunnel.example.test',
            state: 'active',
            status: 'healthy',
          ),
          const TunnelLink(
            id: 't2',
            name: 'grafana',
            url: 'https://grafana.tunnel.example.test',
            state: 'paused',
            status: 'paused',
          ),
        ];
        return core;
      }

      late FakeCore core;

      // One broken step must not cost the screens after it: say which one failed and carry on.
      Future<void> step(Future<void> Function() body) async {
        try {
          await body();
        } catch (e) {
          // ignore: avoid_print
          print('SCREEN STEP FAILED: $e');
        }
      }

      const vpnOn = VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1'));

      // Sign-in: start, the code, a different server, a failure.
      await step(() async {
        core = signedOut();
        await boot(core);
        await shot('02-sign-in');
        await tap(find.text('Use a different server'));
        await shot('03-sign-in-server');
        await tap(find.text('Cancel'));
      });

      await step(() async {
        core = signedOut()..onSignInWait = () => Completer<Account>().future;
        await boot(core);
        await tap(find.text('Sign in'));
        await shot('04-sign-in-code');
      });

      await step(() async {
        core = signedOut()
          ..onSignInWait = () async => throw failure(
            'expired',
            'The sign-in code expired before it was approved. Start again for a new code.',
          );
        await boot(core);
        await tap(find.text('Sign in'));
        await shot('05-sign-in-failed');

        // Home: the VPN switch, machines, the menu.
      });

      await step(() async {
        core = home();
        await boot(core);
        await shot('06-home');
        await openDrawer();
        await shot('06b-home-drawer');
        await tester.tapAt(const Offset(350, 400)); // the scrim closes it
        await settle();
        await tester.enterText(find.byType(TextField), 'na');
        await settle();
        await shot('06c-home-search');
        await tester.enterText(find.byType(TextField), '');
        await settle();
        core.emit(vpnOn);
        await shot('07-home-vpn-on');
        core.emit(
          const VpnEvent(
            VpnState(
              VpnPhase.error,
              message: 'Android did not allow the VPN. Turn it on again from Paperboat.',
            ),
          ),
        );
        await shot('08-home-vpn-error');
        core.emit(vpnOn);
        await tap(find.byTooltip('Actions for nas'));
        await shot('09-machine-menu');
        await tap(find.text('Open in browser'));
        await shot('10-browser-http');
      });

      await step(() async {
        core = home()..caInstalled = true;
        await boot(core);
        core.emit(vpnOn);
        await tap(find.byTooltip('Actions for nas'));
        await tap(find.text('Open in browser'));
        await shot('11-browser-https');
      });

      await step(() async {
        core = home();
        await boot(core);
        await tap(find.byTooltip('Actions for nas'));
        await tap(find.text('Open in browser'));
        await shot('12-browser-vpn-off');

        // Machine details, and why something is not available.
      });

      await step(() async {
        core = home();
        await boot(core);
        await tap(find.byTooltip('Actions for nas'));
        await tap(find.text('Details'));
        await shot('13-details-terminals');
        await tap(find.textContaining('Previews').first);
        await shot('13b-details-previews');
        await tap(find.textContaining('Tunnels').first);
        await shot('13c-details-tunnels');
        await tap(find.byTooltip('More'));
        await tap(find.text('Machine info'));
        await shot('13d-machine-info');
        await tester.tapAt(const Offset(5, 5));
        await settle();
        await tester.pageBack();
        await settle();
        await tap(find.text('desk'));
        await shot('14-details-not-allowed');
        await tester.pageBack();
        await settle();
        await tap(find.byTooltip('Actions for pi'));
        await tap(find.text('Details'));
        await shot('15-details-not-set-up');
        await tap(find.textContaining('Previews').first);
        await shot('15b-details-previews-empty');
        await tester.pageBack();
        await settle();
        await tap(find.text('laptop'));
        await shot('16-details-offline');
      });

      await step(() async {
        core = home()
          ..listError = failure(
            'network',
            'Paperboat could not list your previews. Check the connection. Support reference: support_ab12.',
          );
        await boot(core);
        await tap(find.byTooltip('Actions for nas'));
        await tap(find.text('Details'));
        await tap(find.textContaining('Previews').first);
        await shot('16b-details-previews-error');
      });

      await step(() async {
        core = home()
          ..tunnels = [
            for (var i = 0; i < 120; i++)
              TunnelLink(
                id: 't$i',
                name: 'service-$i',
                url: 'https://service-$i.tunnel.example.test',
                state: i % 3 == 0 ? 'paused' : 'active',
                status: i % 3 == 0 ? 'paused' : 'healthy',
              ),
          ];
        await boot(core);
        await tap(find.byTooltip('Actions for nas'));
        await tap(find.text('Details'));
        await tap(find.textContaining('Tunnels').first);
        await shot('16c-details-tunnels-many');
        await tester.enterText(find.byType(TextField), 'service-11');
        await tester.pump(const Duration(milliseconds: 400));
        await settle();
        await shot('16d-details-tunnels-search');
      });

      await step(() async {
        core = home()
          ..terminals = [
            for (var i = 0; i < 120; i++)
              TerminalRow(
                id: 's$i',
                name: 'session-$i',
                machineId: 'm1',
                machine: 'nas',
                state: 'running',
                folder: '/home/ada/project-$i',
                lastActiveAt: DateTime.now().subtract(Duration(minutes: i)),
              ),
          ];
        await boot(core);
        await tap(find.byTooltip('Actions for nas'));
        await tap(find.text('Details'));
        await shot('16e-details-terminals-50');

        // Files.
      });

      await step(() async {
        core = home()
          ..onInbox = () async => InboxList([
            InboxFile(
              id: 'f1',
              name: 'report.pdf',
              size: 1536000,
              receivedAt: DateTime.now().subtract(const Duration(minutes: 5)),
              fromMachine: 'nas',
            ),
            InboxFile(
              id: 'f2',
              name: 'backup.tar.gz',
              size: 84000000,
              receivedAt: DateTime.now().subtract(const Duration(hours: 3)),
              fromMachine: 'nas',
            ),
          ]);
        await boot(core);
        await goTo('Files');
        await shot('17-files');
        core.emit(
          const TransferEvent(
            Transfer(
              id: 't1',
              machineId: 'm1',
              name: 'photo.jpg',
              sent: 1024,
              size: 2048,
              phase: TransferPhase.sending,
            ),
          ),
        );
        await shot('18-files-sending');
        await tap(find.text('Send files'));
        await shot('19-files-choose-machine');
      });

      await step(() async {
        core = FakeCore()
          ..onMachines = () async => MachineList([laptop, desk, pi]);
        await boot(core);
        await goTo('Files');
        await shot('20-files-cannot-receive');

        // Settings and the certificate.
      });

      await step(() async {
        core = home();
        await boot(core);
        core.emit(vpnOn);
        await tap(find.byTooltip('Account and settings'));
        await shot('21-settings');
        await tester.drag(find.byType(ListView).first, const Offset(0, -700));
        await shot('22-settings-bottom');
        await tester.drag(find.byType(ListView).first, const Offset(0, 700));
        await tap(find.text('Browser HTTPS'));
        await shot('23-certificate-not-installed');
        await tap(find.text('Save certificate'));
        await shot('23b-certificate-saved');
      });

      await step(() async {
        core = home()..caInstalled = true;
        await boot(core);
        await tap(find.byTooltip('Account and settings'));
        await tap(find.text('Browser HTTPS'));
        await shot('24-certificate-installed');

        // The console's global pages, and the quick terminal.
      });

      await step(() async {
        core = home();
        await boot(core);
        await goTo('Terminals');
        await shot('25-terminals');
        await tap(find.widgetWithText(ChoiceChip, 'Closed'));
        await shot('25b-terminals-closed');
        await goTo('Previews');
        await shot('26-previews');
        await goTo('Tunnels');
        await shot('27-tunnels');
      });

      await step(() async {
        core = home()
          ..terminals = [
            for (var i = 0; i < 120; i++)
              TerminalRow(
                id: 's$i',
                name: 'session-$i',
                machineId: 'm1',
                machine: 'nas',
                state: 'running',
                folder: '/home/ada/project-$i',
              ),
          ];
        await boot(core);
        await goTo('Terminals');
        await shot('28-terminals-many');
      });

      await step(() async {
        core = home();
        await boot(core);
        await tap(find.byTooltip('Actions for nas'));
        await tap(find.text('Quick terminal'));
        await shot('29-quick-terminal');
      });
    });
  }
}
