import 'dart:async';

import 'package:flutter/widgets.dart';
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
              'onboarded': 'yes',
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

      // The bottom bar's destination, not a card or header that happens to say the same word.
      Finder tab(String label) => find.descendant(
        of: find.byType(NavigationBar),
        matching: find.text(label),
      );

      Future<void> tap(Finder finder) async {
        await tester.tap(finder.first);
        await settle();
      }

      FakeCore signedOut() =>
          FakeCore()
            ..state = const CoreState(signedIn: false, vpn: VpnState.off);
      FakeCore home() {
        final core = FakeCore();
        core.onMachines = () async => MachineList([nas, laptop, desk, pi]);
        core.onSessions = (_) async => const [
          TerminalSession(
            id: 'work',
            name: 'work',
            attached: 1,
            title: 'vim notes.md',
          ),
          TerminalSession(id: 'logs', name: 'logs'),
        ];
        core.onLinks = (id) async => id != 'm1'
            ? const MachineLinks()
            : const MachineLinks(
                previews: [
                  PreviewLink(
                    id: 'p1',
                    url: 'https://3000-nas.preview.example.test',
                    target: 'localhost:3000',
                    state: 'active',
                  ),
                ],
                tunnels: [
                  TunnelLink(
                    id: 't1',
                    name: 'api',
                    url: 'https://api.tunnel.example.test',
                    state: 'active',
                  ),
                  TunnelLink(
                    id: 't2',
                    name: 'grafana',
                    url: 'https://grafana.tunnel.example.test',
                    state: 'stopped',
                  ),
                ],
              );
        return core;
      }

      const vpnOn = VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1'));

      // Sign-in: start, the code, a different server, a failure.
      var core = signedOut();
      await boot(core, stored: {'onboarded': 'no'});
      await shot('01-onboarding');
      await tap(find.text('Skip'));
      await shot('02-sign-in');
      await tap(find.text('Use a different server'));
      await shot('03-sign-in-server');
      await tap(find.text('Cancel'));
      core = signedOut()..onSignInWait = () => Completer<Account>().future;
      await boot(core);
      await tap(find.text('Sign in'));
      await shot('04-sign-in-code');
      core = signedOut()
        ..onSignInWait = () async => throw failure(
          'expired',
          'The sign-in code expired before it was approved. Start again for a new code.',
        );
      await boot(core);
      await tap(find.text('Sign in'));
      await shot('05-sign-in-failed');

      // Home: the VPN switch, machines, the menu.
      core = home();
      await boot(core);
      await shot('06-home');
      core.emit(vpnOn);
      await shot('07-home-vpn-on');
      core.emit(
        const VpnEvent(
          VpnState(
            VpnPhase.error,
            message: 'The VPN stopped. Turn it on again.',
          ),
        ),
      );
      await shot('08-home-vpn-error');
      core.emit(vpnOn);
      await tap(find.byTooltip('Actions for nas'));
      await shot('09-machine-menu');
      await tap(find.text('Open in browser'));
      await shot('10-browser-http');

      core = home()..caInstalled = true;
      await boot(core);
      core.emit(vpnOn);
      await tap(find.byTooltip('Actions for nas'));
      await tap(find.text('Open in browser'));
      await shot('11-browser-https');

      core = home();
      await boot(core);
      await tap(find.byTooltip('Actions for nas'));
      await tap(find.text('Open in browser'));
      await shot('12-browser-vpn-off');

      // Machine details, and why something is not available.
      core = home();
      await boot(core);
      await tap(find.byTooltip('Actions for nas'));
      await tap(find.text('Details'));
      await shot('13-details-nas');
      await tester.drag(find.byType(ListView).first, const Offset(0, -900));
      await shot('13b-details-previews-tunnels');
      await tester.pageBack();
      await settle();
      await tap(find.text('desk'));
      await shot('14-details-not-allowed');
      await tester.pageBack();
      await settle();
      await tap(find.text('pi'));
      await shot('15-details-not-set-up');
      await tester.drag(find.byType(ListView).first, const Offset(0, -900));
      await shot('15b-details-previews-tunnels-empty');
      await tester.pageBack();
      await settle();
      await tap(find.text('laptop'));
      await shot('16-details-offline');

      core = home()
        ..onLinks = (_) async => throw failure(
          'network',
          'Paperboat could not list previews and tunnels. Check the connection. Support reference: support_ab12.',
        );
      await boot(core);
      await tap(find.byTooltip('Actions for nas'));
      await tap(find.text('Details'));
      await tester.drag(find.byType(ListView).first, const Offset(0, -900));
      await shot('16b-details-previews-tunnels-error');

      // Files.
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
      await tap(tab('Files'));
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

      core = FakeCore()
        ..onMachines = () async => MachineList([laptop, desk, pi]);
      await boot(core);
      await tap(tab('Files'));
      await shot('20-files-cannot-receive');

      // The VPN tab, with the Chrome nearby-devices help at its foot.
      core = home();
      await boot(core);
      core.emit(vpnOn);
      await tap(tab('VPN'));
      await shot('25-vpn');
      await tester.drag(find.byType(Scrollable).last, const Offset(0, -900));
      await shot('26-vpn-bottom');

      // Settings and the certificate.
      core = home();
      await boot(core);
      await tap(tab('Settings'));
      await shot('21-settings');
      await tester.drag(find.byType(ListView).first, const Offset(0, -700));
      await shot('22-settings-bottom');
      await tester.drag(find.byType(ListView).first, const Offset(0, 700));
      await tap(find.text('Browser HTTPS'));
      await shot('23-certificate-not-installed');
      core = home()..caInstalled = true;
      await boot(core);
      await tap(tab('Settings'));
      await tap(find.text('Browser HTTPS'));
      await shot('24-certificate-installed');
    });
  }
}
