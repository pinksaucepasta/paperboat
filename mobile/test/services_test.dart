import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/ui/exit_node.dart';
import 'package:paperboat/ui/format.dart';
import 'package:paperboat/ui/service_sheet.dart';
import 'package:paperboat/ui/services_list.dart';
import 'package:paperboat/widgets/copy.dart';

import 'fake_core.dart';
import 'harness.dart';

const _mac = '3c:5a:b4:12:9f:01';
const _vpnOn = VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1'));

const _printer = PublishedService(
  id: 's1',
  name: 'printer',
  target: '192.168.1.20',
  ports: '80',
  address: '100.127.128.5',
  localAddress: '127.100.128.5',
  host: 'printer.nas.example.test',
  mac: _mac,
);

const _jellyfin = PublishedService(
  id: 'a1',
  name: 'jellyfin',
  kind: 'port',
  ports: '8096',
  host: 'jellyfin.nas.example.test',
  address: '100.127.0.5:8096',
  localAddress: '127.100.0.5:8096',
);

const _office = PublishedService(
  id: 'n1',
  name: 'office',
  kind: 'subnet',
  target: '192.168.1.0/24',
  host: 'office.nas.example.test',
  hostCount: 1,
  devices: [
    PublishedService(
      target: '192.168.1.50',
      ports: '22',
      address: '100.127.128.6',
    ),
  ],
);

/// [_printer] as another read says it.
PublishedService _device({
  String mac = _mac,
  String state = '',
  String error = '',
  String host = 'printer.nas.example.test',
}) => PublishedService(
  id: 's1',
  name: 'printer',
  target: '192.168.1.20',
  ports: '80',
  address: '100.127.128.5',
  host: host,
  mac: mac,
  wakeState: state,
  wakeError: error,
);

void main() {
  test('an app on another device is an app that opens by its name', () {
    const app = PublishedService(
      id: 'c1',
      name: 'deploy',
      kind: 'host_port',
      target: '192.168.1.20',
      ports: '8000',
      host: 'deploy.example.test',
    );
    expect(app.type, 'App');
    expect(app.opensInBrowser, isTrue);
    expect(serviceSummary(app), startsWith('deploy.example.test\nApp'));
    expect(serviceTypeIcon('port'), Icons.web_asset_outlined);
    expect(serviceTypeIcon('host_port'), Icons.web_asset_outlined);
    expect(serviceTypeIcon('host'), Icons.desktop_windows_outlined);
    expect(serviceTypeIcon('subnet'), Icons.lan_outlined);
    expect(serviceTypeIcon('exit'), Icons.alt_route);
  });

  Future<FakeCore> openServices(
    WidgetTester tester,
    List<PublishedService> services, {
    bool online = true,
  }) async {
    final core = FakeCore()
      ..services = services
      ..onMachines = () async => MachineList([
        Machine.fromJson({
          'id': 'm1',
          'alias': 'nas',
          'online': online,
          'state': online ? 'online' : 'offline',
        }),
      ]);
    await pumpApp(tester, core);
    await tester.tap(machineNamed('nas'));
    await settle(tester);
    await tester.tap(find.textContaining('Services'));
    await settle(tester);
    return core;
  }

  Future<FakeCore> openList(
    WidgetTester tester, {
    PublishedService? printer,
    bool online = true,
  }) => openServices(tester, [printer ?? _printer, _office], online: online);

  Future<void> open(WidgetTester tester, String row) async {
    await reach(tester, find.text(row));
    await tester.tap(find.text(row));
    await settle(tester);
  }

  /// The sheet is a lazy list: scrolls it until [finder] is built.
  Future<void> inSheet(WidgetTester tester, Finder finder) async {
    await reach(tester, finder, within: find.byType(BottomSheet));
    await settle(tester);
  }

  testWidgets('the list is the console\'s: names, addresses, types, ports', (
    tester,
  ) async {
    await openServices(tester, const [
      _jellyfin,
      _printer,
      _office,
      PublishedService(
        id: 'exit:m1',
        name: 'nas',
        kind: 'exit',
        command: 'pb exit use nas',
      ),
    ]);
    for (final line in [
      'jellyfin.nas.example.test\nApp · port 8096',
      'printer.nas.example.test\nDevice · port 80',
      '192.168.1.0/24 · 1 device\nNetwork',
      'pb exit use nas\nExit node',
    ]) {
      expect(find.text(line), findsOneWidget, reason: line);
    }
    // The tab counts the rows, and nothing else is listed: no raw ports the machine merely listens on.
    expect(find.text('Services · 4'), findsOneWidget);
    expect(find.textContaining('UDP'), findsNothing);
    expect(find.byType(CopyRow), findsNothing);
    expect(find.byType(OutlinedButton), findsNothing);
  });

  testWidgets('a tap opens the details, with each address to copy', (
    tester,
  ) async {
    final core = await openList(tester);
    await open(tester, 'printer');
    expect(copyRow('printer.nas.example.test'), findsOneWidget);
    await inSheet(tester, copyRow('100.127.128.5'));
    await tester.tap(find.text('100.127.128.5'));
    await settle(tester);
    expect(find.text('App IP copied'), findsOneWidget);
    await inSheet(tester, find.text(_mac));
    expect(find.text('Network card'), findsOneWidget);
    core.emit(_vpnOn);
    await settle(tester);
    await inSheet(tester, find.text('Open in browser'));
    await tester.tap(find.text('Open in browser'));
    await settle(tester);
    expect(
      core.calls,
      contains('browser.open http://printer.nas.example.test'),
    );
  });

  testWidgets('New tunnel opens the console\'s form for the service', (
    tester,
  ) async {
    final core = await openList(tester);
    await open(tester, 'printer');
    await inSheet(tester, find.text('New tunnel'));
    await tester.tap(find.text('New tunnel'));
    await settle(tester);
    expect(
      core.calls.where(
        (call) =>
            call.startsWith('browser.open ') &&
            call.contains('/services?') &&
            call.endsWith('service=s1&tunnel=1'),
      ),
      hasLength(1),
    );
  });

  testWidgets('the sheet lists the tunnels that forward to it', (tester) async {
    final core = await openList(tester);
    core.serviceTunnels['s1'] = const [
      TunnelLink(
        id: 't1',
        name: 'print-web',
        url: 'https://print.example.test',
        state: 'active',
        status: 'healthy',
      ),
      TunnelLink(id: 't2', name: 'print-old', url: '', state: 'paused'),
    ];
    await open(tester, 'printer');
    await inSheet(tester, find.text('print-web'));
    expect(find.byTooltip('Actions for print-web'), findsOneWidget);
    await tester.tap(find.text('print-web'));
    await settle(tester);
    expect(core.calls, contains('browser.open https://print.example.test'));
    await inSheet(tester, find.text('print-old'));
    await inSheet(tester, find.text('New tunnel'));
    expect(find.text('New tunnel'), findsOneWidget);
  });

  testWidgets('no tunnels: only New tunnel', (tester) async {
    final core = await openList(tester);
    await open(tester, 'printer');
    await inSheet(tester, find.text('New tunnel'));
    expect(core.calls, contains('tunnels.list service s1'));
    expect(find.text('Tunnels'), findsNothing);
    expect(find.textContaining('Couldn’t load'), findsNothing);
  });

  testWidgets('tunnels that cannot be read say so, and Retry reads them', (
    tester,
  ) async {
    final core = await openList(tester);
    core.serviceTunnelsError = failure('network', 'No connection.');
    await open(tester, 'printer');
    await inSheet(tester, find.text('Couldn’t load tunnels.'));
    await inSheet(tester, find.text('New tunnel'));
    core.serviceTunnelsError = null;
    core.serviceTunnels['s1'] = const [
      TunnelLink(id: 't1', name: 'print-web', url: '', state: 'paused'),
    ];
    await inSheet(tester, find.text('Retry'));
    await tester.tap(find.text('Retry'));
    await settle(tester);
    await inSheet(tester, find.text('print-web'));
    expect(find.text('Couldn’t load tunnels.'), findsNothing);
  });

  testWidgets('two buttons side by side, or one across the sheet', (
    tester,
  ) async {
    await openList(tester);
    await open(tester, 'printer');
    await inSheet(tester, find.text('Wake'));
    final browser = find.ancestor(
      of: find.text('Open in browser'),
      matching: find.bySubtype<FilledButton>(),
    );
    final wake = find.ancestor(
      of: find.text('Wake'),
      matching: find.bySubtype<OutlinedButton>(),
    );
    expect(tester.getTopLeft(browser).dy, tester.getTopLeft(wake).dy);
    expect(tester.getSize(browser).width, tester.getSize(wake).width);
  });

  testWidgets('Wake alone is filled and takes the width', (tester) async {
    await openList(tester, printer: _device(host: ''));
    await open(tester, 'printer');
    await inSheet(tester, find.text('Wake'));
    expect(find.text('Open in browser'), findsNothing);
    final wake = find.ancestor(
      of: find.text('Wake'),
      matching: find.bySubtype<FilledButton>(),
    );
    expect(
      tester.getSize(wake).width,
      tester.getSize(find.byType(BottomSheet)).width - 32,
    );
  });

  testWidgets('a network\'s devices are in its details, without actions', (
    tester,
  ) async {
    await openList(tester);
    await open(tester, 'office');
    await inSheet(tester, find.text('192.168.1.50'));
    await tester.tap(find.text('192.168.1.50'));
    await settle(tester);
    expect(copyRow('100.127.128.6'), findsOneWidget);
    expect(find.text('Open in browser'), findsNothing);
    expect(find.text('Wake'), findsNothing);
  });

  T button<T extends ButtonStyleButton>(WidgetTester tester, String label) =>
      tester.widget<T>(
        find.ancestor(of: find.text(label), matching: find.bySubtype<T>()),
      );

  bool enabled(WidgetTester tester, [String label = 'Wake']) =>
      button<ButtonStyleButton>(tester, label).onPressed != null;

  const caveat = 'Only works if Wake-on-LAN is on.';

  testWidgets('Wake asks once, checks, and says the device is on', (
    tester,
  ) async {
    final core = await openList(tester);
    await open(tester, 'printer');
    await inSheet(tester, find.text('Wake'));
    expect(find.text(caveat), findsOneWidget);
    core.services = [_device(state: 'waiting'), _office];
    await tester.tap(find.text('Wake'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 100));
    expect(core.calls, contains('service.wake s1'));
    expect(find.byType(Dialog), findsNothing);
    expect(find.text('Checking, up to 2 minutes'), findsOneWidget);
    expect(find.byType(CircularProgressIndicator), findsOneWidget);
    expect(enabled(tester, 'Waking'), isFalse);

    core.services = [_device(state: 'on'), _office];
    await tester.pump(const Duration(seconds: 2));
    await settle(tester);
    expect(find.text('printer is on.'), findsOneWidget);
    expect(enabled(tester), isTrue);
    final reads = core.calls.length;
    await tester.pump(const Duration(seconds: 10));
    expect(core.calls.length, reads);
  });

  testWidgets('after a failed wake the reasons are under the row', (
    tester,
  ) async {
    await openList(tester, printer: _device(state: 'no_answer'));
    expect(dotSaying('Offline'), findsOneWidget);
    expect(find.text('Offline'), findsNothing);
    expect(find.textContaining('did not wake up'), findsNothing);
    await open(tester, 'printer');
    await inSheet(
      tester,
      find.text('It was unplugged or has no standby power.'),
    );
    expect(find.text('printer did not wake up.'), findsOneWidget);
    expect(
      find.text('It is on Wi-Fi; most devices only wake by cable.'),
      findsOneWidget,
    );
    expect(
      find.textContaining('Wake-on-LAN is off in its BIOS'),
      findsOneWidget,
    );
  });

  testWidgets('a packet that was not sent says why', (tester) async {
    await openList(
      tester,
      printer: _device(state: 'not_sent', error: 'No such network.'),
    );
    await open(tester, 'printer');
    await inSheet(tester, find.text('No such network.'));
    expect(find.text('nas could not send the wake packet.'), findsOneWidget);
  });

  testWidgets('offline, rows say Offline and Wake is off', (tester) async {
    await openList(tester, online: false);
    expect(dotSaying('Offline'), findsWidgets);
    expect(find.text('Offline'), findsNothing);
    expect(find.textContaining('is offline'), findsNothing);
    await open(tester, 'printer');
    await inSheet(tester, find.text('Wake'));
    expect(find.text('nas is offline.'), findsOneWidget);
    expect(enabled(tester), isFalse);
    expect(enabled(tester, 'Open in browser'), isFalse);
    expect(find.text('Set up HTTPS'), findsNothing);
  });

  testWidgets('a device whose network card is unknown says what to do', (
    tester,
  ) async {
    await openList(tester, printer: _device(mac: ''));
    await open(tester, 'printer');
    await inSheet(tester, find.text('Wake'));
    expect(find.text('Turn it on once so it can be woken.'), findsOneWidget);
    expect(enabled(tester), isFalse);
    expect(find.text('Network card'), findsNothing);
  });

  testWidgets('a machine that publishes nothing points to its page in the '
      'console', (tester) async {
    final core = await openServices(tester, const []);
    expect(find.text('Services are set up in the console.'), findsOneWidget);
    await tester.tap(find.text('Open console'));
    await settle(tester);
    expect(
      core.calls.last,
      'browser.open https://console.example.test/machines/m1/services?workspace=w0',
    );
  });

  testWidgets('an app opens in the browser at its name', (tester) async {
    final core = await openServices(tester, const [_jellyfin]);
    await tester.tap(find.text('jellyfin'));
    await settle(tester);
    expect(copyRow('jellyfin.nas.example.test'), findsOneWidget);
    // With the VPN off it says so and offers to turn it on, as the machine's Open in browser does.
    await reach(
      tester,
      find.text('Turn on VPN'),
      within: find.byType(BottomSheet),
    );
    expect(find.text('The VPN is off'), findsOneWidget);
    expect(
      tester
          .widget<FilledButton>(
            find.ancestor(
              of: find.text('Open in browser'),
              matching: find.bySubtype<FilledButton>(),
            ),
          )
          .onPressed,
      isNull,
    );
    core.emit(_vpnOn);
    await settle(tester);
    expect(find.text('The VPN is off'), findsNothing);
    await reach(
      tester,
      find.text('Open in browser'),
      within: find.byType(BottomSheet),
    );
    await settle(tester);
    await tester.tap(find.text('Open in browser'));
    await settle(tester);
    expect(core.calls.last, contains('://jellyfin.nas.example.test'));
  });

  test('one port is a port, more are ports', () {
    expect(portsText('80'), 'port 80');
    expect(portsText('53/udp'), 'port 53/udp');
    expect(portsText('22,80'), 'ports 22, 80');
    expect(portsText('8000-8100'), 'ports 8000-8100');
  });

  testWidgets('the exit node is chosen beside the VPN switch', (tester) async {
    final core = FakeCore()
      ..exits = const ExitNodes([
        ExitNode(id: 'm1', alias: 'homelab', online: true),
      ]);
    await pumpApp(tester, core);
    core.emit(const VpnEvent(VpnState(VpnPhase.on)));
    await settle(tester);
    await tester.tap(find.byType(ExitNodeRow));
    await settle(tester);
    await tester.tap(find.text('homelab'));
    await settle(tester);
    expect(core.calls, contains('exit.set m1'));
    expect(find.text('homelab'), findsOneWidget);
  });

  test('an exit node that cannot carry traffic says it is blocked', () {
    for (final state in ['offline', 'not_allowed']) {
      expect(
        exitWord(ExitNode(id: 'm1', alias: 'homelab', state: state)),
        contains('blocked'),
      );
    }
  });
}
