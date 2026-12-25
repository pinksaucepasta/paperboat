import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/core.dart';
import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/address_marks.dart';
import '../widgets/copy.dart';
import 'format.dart';
import 'machine_info.dart';
import 'open_url.dart';
import 'paged_list.dart';

/// One thing a machine publishes, as its row and its details show it.
@immutable
class Published {
  const Published._({
    required this.key,
    required this.name,
    this.network = '',
    this.ports = '',
    this.host,
    this.computerIp,
    this.phoneIp,
    this.open = false,
    this.isApp = false,
    this.wakeId,
  });

  /// A published port with a name.
  Published.app(PublishedApp app)
    : this._(
        key: 'app:${app.name}',
        name: app.name,
        network: app.host,
        ports: '${app.port}',
        host: app.host,
        open: true,
        isApp: true,
      );

  /// One of the machine's own UDP ports, which no browser opens.
  Published.udp(Machine m, int port)
    : this._(
        key: 'udp:$port',
        name: 'Port $port',
        network: m.dnsName ?? m.address ?? '',
        ports: '$port',
        computerIp: m.localAddress == null ? null : '${m.localAddress}:$port',
        phoneIp: m.address == null ? null : '${m.address}:$port',
      );

  /// A host on the machine's network, or one host of a subnet ([wakes] false: it has no page or wake of its own).
  Published.host(LanService s, {bool wakes = false})
    : this._(
        key: wakes ? 'lan:${s.id}' : 'subnet:${s.target}',
        name: s.label,
        network: s.target == s.label ? '' : s.target,
        ports: s.ports,
        host: s.host,
        computerIp: s.localAddress,
        phoneIp: s.address,
        open: s.opensInBrowser,
        wakeId: wakes ? s.id : null,
      );

  final String key;
  final String name;

  /// Where it is, the first half of the row's second line.
  final String network;

  /// "22,80", '' until known.
  final String ports;
  final String? host, computerIp, phoneIp;
  final bool open, isApp;

  /// The service id Wake acts on; null for what cannot be woken.
  final String? wakeId;

  String get summary => [
    if (network.isNotEmpty) network,
    if (ports.isNotEmpty) portsText(ports),
  ].join(' · ');
}

List<Published> _published(Machine m) => [
  for (final app in m.apps) Published.app(app),
  for (final port in m.udpPorts) Published.udp(m, port),
  for (final s in m.lanServices)
    if (s.subnet)
      for (final h in s.hosts) Published.host(h)
    else
      Published.host(s, wakes: true),
];

/// What the Services tab and its details read: the machine as last listed and, for its hosts, the network card and what
/// became of the last wake.
class ServicesModel extends ChangeNotifier {
  ServicesModel(this._core, this.machine);

  /// How often a wake is read again, and for how long at most: the server says `waiting` for three minutes.
  static const _every = Duration(seconds: 2);
  static const _most = 90;

  final Core _core;
  Machine machine;
  Map<String, WakeStatus> wake = const {};

  /// Why the network cards could not be read.
  String? failed;

  /// Hosts whose Wake is being asked, and why the last one asked was refused.
  final Set<String> asking = {};
  final Map<String, String> refused = {};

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
    if (machine.lanServices.any((s) => !s.subnet)) {
      final n = ++_reads;
      try {
        final answer = await _core.wakeStatus(machine.id);
        if (_gone || n != _reads) return;
        wake = answer;
        failed = null;
      } catch (e) {
        if (_gone || n != _reads) return;
        failed = errorText(e);
      }
      if (wake.values.any((w) => w.state == 'waiting') && _polls++ < _most) {
        _next = Timer(_every, read);
      }
    }
    notifyListeners();
  }

  Future<void> press(Published p) async {
    final id = p.wakeId!;
    asking.add(id);
    refused.remove(id);
    notifyListeners();
    try {
      await _core.wakeService(id);
      _polls = 0;
    } catch (e) {
      refused[id] = switch (errorCode(e)) {
        'machine_offline' => '${machine.alias} is offline.',
        'no_mac' => _noMac(p),
        _ => errorText(e),
      };
    }
    await read();
    asking.remove(id);
    notifyListeners();
  }

  String _noMac(Published p) =>
      'Turn ${p.name} on once so ${machine.alias} can learn how to wake it.';

  /// The row's third line: a word only for what is known.
  (String, Tone) state(Published p) {
    if (!machine.online) return ('Offline', Tone.idle);
    if (asking.contains(p.wakeId)) return ('Waking', Tone.warn);
    return switch (wake[p.wakeId]?.state) {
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

/// The machine's details sheet, for one published thing: its fields, then what can be done with it.
Future<void> showServiceSheet(
  BuildContext context,
  ServicesModel model,
  Published opened,
) {
  final vpn = AppScope.of(context).vpn;
  return showDetailsSheet(
    context,
    listenable: Listenable.merge([model, vpn]),
    details: (sheet) {
      final p =
          _published(model.machine)
              .where((p) => p.key == opened.key)
              .firstOrNull ??
          opened;
      return _details(sheet, model, p, vpnOn: vpn.state.phase == VpnPhase.on);
    },
  );
}

List<Widget> _details(
  BuildContext context,
  ServicesModel model,
  Published p, {
  required bool vpnOn,
}) {
  final cs = Theme.of(context).colorScheme;
  final phone = phoneMark(vpnOn: vpnOn);
  final (state, tone) = model.state(p);
  final host = p.host;
  final mac = model.wake[p.wakeId]?.mac ?? '';
  return [
    DetailField('Name', p.name),
    if (state.isNotEmpty)
      DetailField(
        'Status',
        state,
        dot: tone == Tone.good,
        dotColor: tone == Tone.warn ? cs.warning : null,
      ),
    if (host != null)
      CopyRow(label: 'Address', value: host, marks: [phone, computerMark]),
    if (p.computerIp != null)
      CopyRow(
        label: 'Computer IP',
        value: p.computerIp!,
        marks: const [computerMark],
      ),
    if (p.phoneIp != null)
      CopyRow(label: 'Phone IP', value: p.phoneIp!, marks: [phone]),
    if (p.ports.isNotEmpty) DetailField('Ports', p.ports.split(',').join(', ')),
    if (mac.isNotEmpty) DetailField('Network card', mac),
    if (p.wakeId != null || (p.open && host != null))
      _Actions(model: model, item: p),
  ];
}

/// The end of the sheet: the buttons, side by side, and under them one line on Wake, or why the last try failed.
class _Actions extends StatelessWidget {
  const _Actions({required this.model, required this.item});

  final ServicesModel model;
  final Published item;

  @override
  Widget build(BuildContext context) {
    final host = item.open ? item.host : null;
    final id = item.wakeId;
    final m = model.machine;
    final status = model.wake[id];
    final waking = model.asking.contains(id) || status?.state == 'waiting';
    final noMac = status != null && status.mac.isEmpty;
    // Not read yet, or the read failed: then a tap reads again.
    final unread = status == null;
    final enabled =
        m.online && !waking && !noMac && (!unread || model.failed != null);
    final wake = !enabled
        ? null
        : unread
        ? model.read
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
          onPressed: () => openUrl(
            context,
            item.isApp
                // As the browser sheet: https once this phone's certificate is installed.
                ? browserUrl(
                    host,
                    certInstalled: AppScope.read(context).cert.installed,
                  )
                : 'https://$host',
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
    final status = model.wake[item.wakeId];
    final refused = model.refused[item.wakeId];
    final failed = m.online && !waking ? status?.state : null;
    if (refused != null) return Text(refused, style: muted);
    if (failed == 'not_sent') {
      return Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text('${m.alias} could not send the wake packet.'),
          if (status!.error.isNotEmpty) Text(status.error, style: muted),
        ],
      );
    }
    if (failed == 'no_answer') {
      return Semantics(
        liveRegion: true,
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text('${item.name} did not wake up.'),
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
        : status == null
        ? (model.failed == null ? '' : 'Couldn’t check. Tap Wake to retry.')
        : status.mac.isEmpty
        ? 'Turn it on once so it can be woken.'
        : waking
        ? 'Checking, up to 2 minutes'
        : status.state == 'on'
        ? '${item.name} is on.'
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
