import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/core.dart';
import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/page_cache.dart';
import '../theme/space.dart';
import '../widgets/address_marks.dart';
import '../widgets/copy.dart';
import '../widgets/section_header.dart';
import '../widgets/states.dart';
import 'ca_tutorial_screen.dart';
import 'exit_node.dart';
import 'format.dart';
import 'lists.dart';
import 'machine_info.dart';
import 'open_url.dart';
import 'paged_list.dart';
import 'vpn_card.dart';

/// What the Services tab and its details read: the console's list for the machine, read again while a wake or a port
/// check is under way.
class ServicesModel extends ChangeNotifier {
  ServicesModel(this._core, this._pages, this.machine) {
    services = _pages.read<PublishedService>('services:${machine.id}')?.items;
  }

  /// How often a wake is read again, and for how long at most: the server says `waiting` for three minutes.
  static const _every = Duration(seconds: 2);
  static const _most = 90;

  final Core _core;
  final PageCache _pages;
  Machine machine;

  /// Null until the first answer.
  List<PublishedService>? services;

  /// Why the list could not be read.
  String? failed;

  /// Devices whose Wake is being asked, and why the last one asked was refused.
  final Set<String> asking = {};
  final Map<String, String> refused = {};

  /// The tunnels forwarding to an app or a device, by its id, and why they could not be read.
  final Map<String, Paged<TunnelLink>> tunnels = {};
  final Map<String, String> tunnelsFailed = {};

  Timer? _next;
  int _reads = 0, _polls = 0;
  bool _gone = false;

  void update(Machine m) {
    machine = m;
    scheduleMicrotask(read); // not while the screen builds
  }

  Future<void> read() async {
    _next?.cancel();
    if (_gone) return;
    final n = ++_reads;
    final scope = _pages.scope;
    try {
      final answer = await _core.servicesList(machine.id);
      if (_gone || n != _reads || scope != _pages.scope) return;
      services = answer;
      failed = null;
      _pages.write(
        'services:${machine.id}',
        Paged(answer, answer.length, null),
        scope: scope,
      );
    } catch (e) {
      if (_gone || n != _reads) return;
      failed = errorText(e);
    }
    final busy =
        services?.any((s) => s.wakeState == 'waiting' || s.portsChecking) ??
        false;
    // A read that failed is tried again: it may be the one after a press, which would have shown the wake.
    final again = busy || (failed != null && services != null);
    // The next wake or check is followed as long as the first.
    if (!again) {
      _polls = 0;
    }
    if (again && _polls++ < _most) _next = Timer(_every, read);
    notifyListeners();
  }

  Future<void> readTunnels(String id) async {
    tunnelsFailed.remove(id);
    notifyListeners();
    try {
      tunnels[id] = await _core.tunnelsList(serviceId: id);
    } catch (e) {
      tunnelsFailed[id] = errorText(e);
    }
    notifyListeners();
  }

  /// [opened] as it was last read.
  PublishedService current(PublishedService opened) {
    for (final s in services ?? const <PublishedService>[]) {
      if (s.key == opened.key) return s;
      for (final d in s.devices) {
        if (d.key == opened.key) return d;
      }
    }
    return opened;
  }

  Future<void> press(PublishedService p) async {
    asking.add(p.id);
    refused.remove(p.id);
    notifyListeners();
    try {
      await _core.wakeService(p.id);
      _polls = 0;
    } catch (e) {
      refused[p.id] = switch (errorCode(e)) {
        'machine_offline' => '${machine.alias} is offline.',
        'no_mac' =>
          'Turn ${p.label} on once so ${machine.alias} can learn how to wake it.',
        _ => errorText(e),
      };
    }
    await read();
    asking.remove(p.id);
    notifyListeners();
  }

  /// The word after a row's name: only for what is known.
  (String, Tone) state(PublishedService p) {
    if (p.noAccess) return ('No access', Tone.idle);
    if (!machine.online) return ('Offline', Tone.idle);
    if (asking.contains(p.id)) return ('Waking', Tone.warn);
    return switch (p.wakeState) {
      'on' => ('On', Tone.good),
      'waiting' => ('Waking', Tone.warn),
      'no_answer' => ('Offline', Tone.idle),
      _ => ('', Tone.idle),
    };
  }

  @override
  void notifyListeners() {
    if (!_gone) super.notifyListeners();
  }

  @override
  void dispose() {
    _gone = true;
    _next?.cancel();
    super.dispose();
  }
}

/// "2 devices"; '' for what is no network.
String deviceCount(PublishedService p) => p.kind != 'subnet'
    ? ''
    : p.hostCount == 1
    ? '1 device'
    : '${p.hostCount} devices';

/// A row's two lines: where it is reached, then what it is and on which ports, as the console's columns say.
String serviceSummary(PublishedService p) {
  final where = switch (p.kind) {
    'exit' => p.command,
    'subnet' => [p.target, deviceCount(p)].join(' · '),
    _ => p.host.isEmpty ? p.target : p.host,
  };
  final ports = p.ports.isNotEmpty
      ? portsText(p.ports)
      : p.portsChecking
      ? 'checking ports…'
      : p.kind == 'host'
      ? 'no ports yet'
      : '';
  final what = [
    // A network's devices have no type of their own.
    if (p.id.isNotEmpty) p.type,
    if (ports.isNotEmpty) ports,
  ].join(' · ');
  return [where, if (what.isNotEmpty) what].join('\n');
}

/// The machine's details sheet, for one row: its fields, then what can be done with it.
Future<void> showServiceSheet(
  BuildContext context,
  ServicesModel model,
  PublishedService opened,
) {
  final models = AppScope.of(context);
  final vpn = models.vpn;
  final id = _listsTunnels(opened) ? opened.id : null;
  void readTunnels() {
    if (id != null && models.lists.covers('tunnels')) model.readTunnels(id);
  }

  if (id != null) model.readTunnels(id);
  models.lists.addListener(readTunnels);
  return showDetailsSheet(
    context,
    listenable: Listenable.merge([model, vpn, models.cert]),
    details: (sheet) => _details(
      sheet,
      model,
      model.current(opened),
      vpnOn: vpn.state.phase == VpnPhase.on,
    ),
  ).whenComplete(() => models.lists.removeListener(readTunnels));
}

bool _listsTunnels(PublishedService p) =>
    p.id.isNotEmpty && p.kind != 'exit' && !p.noAccess;

List<Widget> _details(
  BuildContext context,
  ServicesModel model,
  PublishedService p, {
  required bool vpnOn,
}) {
  final cs = Theme.of(context).colorScheme;
  final phone = phoneMark(vpnOn: vpnOn);
  final (state, tone) = model.state(p);
  final host = p.host;
  return [
    DetailField('Name', p.label),
    if (p.id.isNotEmpty) DetailField('Type', p.type),
    if (state.isNotEmpty)
      DetailField(
        'Status',
        state,
        dot: tone == Tone.good,
        dotColor: tone == Tone.warn ? cs.warning : null,
      ),
    if (p.kind == 'exit') ...[
      CopyRow(label: 'Command', value: p.command, marks: const [computerMark]),
      const ExitNodeRow(),
    ],
    if (host.isNotEmpty && p.kind != 'subnet')
      CopyRow(label: 'Address', value: host, marks: [phone, computerMark]),
    if (p.localAddress != null)
      CopyRow(
        label: 'Computer IP',
        value: p.localAddress!,
        marks: const [computerMark],
      ),
    if (p.address != null)
      CopyRow(label: 'App IP', value: p.address!, marks: [phone]),
    if (p.target.isNotEmpty && p.target != p.label)
      DetailField('On its network', p.target),
    if (p.ports.isNotEmpty) DetailField('Ports', p.ports.split(',').join(', ')),
    if (p.mac.isNotEmpty) DetailField('Network card', p.mac),
    if (p.wakeable || p.opensInBrowser)
      _Actions(model: model, item: p, vpnOn: vpnOn),
    if (_listsTunnels(p)) ..._tunnels(context, model, p.id),
    if (p.canTunnel)
      Padding(
        padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x4),
        child: OutlinedButton(
          onPressed: () =>
              openConsoleServices(context, model.machine.id, tunnelOf: p.id),
          child: _oneLine('New tunnel'),
        ),
      ),
    if (p.kind == 'subnet') ...[
      if (p.devices.isEmpty)
        const DetailField('Devices', 'No devices found yet.'),
      for (final d in p.devices)
        ListRow(
          item: ListItem(
            title: d.label,
            subtitle: serviceSummary(d),
            subtitleLines: 3,
            onTap: () => showServiceSheet(context, model, d),
          ),
        ),
    ],
  ];
}

/// The tunnels forwarding here, running then paused, in the Tunnels tab's rows; nothing when there are none.
List<Widget> _tunnels(BuildContext context, ServicesModel model, String id) {
  final page = model.tunnels[id];
  final failed = model.tunnelsFailed[id];
  if (page == null && failed != null) {
    return [
      LoadError(
        what: 'tunnels',
        message: failed,
        onRetry: () => model.readTunnels(id),
      ),
    ];
  }
  if (page == null || page.items.isEmpty) return const [];
  final more = page.total - page.items.length;
  return [
    const SectionHeader('Tunnels'),
    for (final t in page.items)
      ListRow(item: tunnelItem(context, t, machine: model.machine)),
    // shortcut: the first page only; page here if one app gets more than 50.
    if (more > 0) DetailField('More', '$more more in the Tunnels tab'),
  ];
}

/// The end of the sheet: the buttons, side by side, and under them one line on Wake, or why the last try failed.
class _Actions extends StatelessWidget {
  const _Actions({
    required this.model,
    required this.item,
    required this.vpnOn,
  });

  final ServicesModel model;
  final PublishedService item;
  final bool vpnOn;

  @override
  Widget build(BuildContext context) {
    final host = item.opensInBrowser ? item.host : null;
    final id = item.wakeable ? item.id : null;
    final m = model.machine;
    final installed = AppScope.read(context).cert.installed;
    // The Status line says why it cannot open.
    final canOpen = vpnOn && m.online && !item.noAccess;
    final waking = model.asking.contains(id) || item.wakeState == 'waiting';
    final wake = !m.online || waking || item.mac.isEmpty
        ? null
        : () => model.press(item);
    final icon = waking && m.online
        ? const SizedBox.square(
            dimension: 18,
            child: CircularProgressIndicator(strokeWidth: 2),
          )
        : const Icon(Icons.power_settings_new);
    final label = _oneLine(waking && m.online ? 'Waking' : 'Wake');
    final buttons = [
      if (host != null)
        FilledButton(
          // https once this phone's certificate is installed.
          onPressed: !canOpen
              ? null
              : () => openUrl(
                  context,
                  browserUrl(host, certInstalled: installed),
                ),
          child: _oneLine('Open in browser'),
        ),
      if (id != null)
        // Filled when it is the only thing to do here.
        host == null
            ? FilledButton.icon(onPressed: wake, icon: icon, label: label)
            : OutlinedButton.icon(onPressed: wake, icon: icon, label: label),
    ];
    return Padding(
      padding: const EdgeInsets.all(Space.x4),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (host != null && !vpnOn) ...[
            const VpnOffCard(),
            const SizedBox(height: Space.x3),
          ],
          Row(
            children: [
              for (final (i, button) in buttons.indexed) ...[
                if (i > 0) const SizedBox(width: Space.x3),
                Expanded(child: button),
              ],
            ],
          ),
          if (id != null) ...[
            const SizedBox(height: Space.x2),
            _underWake(context, waking: waking),
          ],
          if (host != null && canOpen) ...[
            const SizedBox(height: Space.x3),
            Align(
              alignment: Alignment.centerLeft,
              child: HttpsNote(
                installed: installed,
                forced: forcedHttps(host),
                onSetUp: () {
                  final navigator = Navigator.of(context);
                  navigator.pop();
                  navigator.push(
                    MaterialPageRoute<void>(
                      builder: (_) => const CaTutorialScreen(),
                    ),
                  );
                },
              ),
            ),
          ],
        ],
      ),
    );
  }

  Widget _underWake(BuildContext context, {required bool waking}) {
    final theme = Theme.of(context);
    final muted = theme.textTheme.bodySmall?.copyWith(
      color: theme.colorScheme.onSurfaceVariant,
    );
    final m = model.machine;
    final refused = model.refused[item.id];
    final failed = m.online && !waking ? item.wakeState : null;
    if (refused != null) return Text(refused, style: muted);
    if (failed == 'not_sent') {
      return Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text('${m.alias} could not send the wake packet.'),
          if (item.wakeError.isNotEmpty) Text(item.wakeError, style: muted),
        ],
      );
    }
    if (failed == 'no_answer') {
      return Semantics(
        liveRegion: true,
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text('${item.label} did not wake up.'),
            for (final (i, reason) in const [
              'Wake-on-LAN is off in its BIOS/UEFI or system settings (Windows: network adapter, Power '
                  'Management; NAS: power settings).',
              'It is on Wi-Fi; most devices only wake by cable.',
              'It was unplugged or has no standby power.',
            ].indexed)
              Padding(
                padding: const EdgeInsets.only(top: Space.x1),
                child: Row(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    SizedBox(
                      width: Space.x4,
                      child: Text('${i + 1}.', style: muted),
                    ),
                    Expanded(child: Text(reason, style: muted)),
                  ],
                ),
              ),
          ],
        ),
      );
    }
    final line = !m.online
        ? '${m.alias} is offline.'
        : item.mac.isEmpty
        ? 'Turn it on once so it can be woken.'
        : waking
        ? 'Checking, up to 2 minutes'
        : item.wakeState == 'on'
        ? '${item.label} is on.'
        : 'Only works if Wake-on-LAN is on.';
    return Semantics(liveRegion: true, child: _oneLine(line, style: muted));
  }
}

/// Never wraps: what does not fit (large text, a long name) is drawn smaller.
Widget _oneLine(String text, {TextStyle? style}) => FittedBox(
  fit: BoxFit.scaleDown,
  alignment: Alignment.centerLeft,
  child: Text(text, maxLines: 1, softWrap: false, style: style),
);

/// Which scheme an address opens with, and the way to https.
class HttpsNote extends StatelessWidget {
  const HttpsNote({
    super.key,
    required this.installed,
    required this.forced,
    required this.onSetUp,
  });

  final bool? installed;
  final bool forced;
  final VoidCallback onSetUp;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final muted = text.bodySmall?.copyWith(color: cs.onSurfaceVariant);
    if (installed == true) {
      return Row(
        children: [
          Icon(Icons.lock_outline, size: 18, color: cs.success),
          const SizedBox(width: Space.x2),
          Expanded(child: Text('Opens over https', style: muted)),
        ],
      );
    }
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text(
          forced
              ? 'Opens over http. Chrome sends .dev and .app names to https, '
                    'which needs this phone’s certificate.'
              : 'Opens over http. Install this phone’s certificate for https.',
          style: muted,
        ),
        const SizedBox(height: Space.x2),
        OutlinedButton(onPressed: onSetUp, child: const Text('Set up HTTPS')),
      ],
    );
  }
}
