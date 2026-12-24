import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/address_marks.dart';
import '../widgets/copy.dart';
import '../widgets/section_header.dart';
import '../widgets/states.dart';
import '../widgets/tap_row.dart';
import 'format.dart';
import 'open_url.dart';

/// What [machine] publishes from its network (hosts, and the hosts of published subnets) and its own UDP ports, which no
/// browser opens, each with its name and both IPs. A tap copies one.
class ServicesList extends StatefulWidget {
  const ServicesList({super.key, required this.machine});

  final Machine machine;

  @override
  State<ServicesList> createState() => _ServicesListState();
}

class _ServicesListState extends State<ServicesList> {
  /// How often a wake is read again, and for how long at most: the server says `waiting` for three minutes.
  static const _every = Duration(seconds: 2);
  static const _most = 90;

  Map<String, WakeStatus> _wake = const {};
  String? _failed;
  final Set<String> _asking = {};
  Timer? _next;
  int _reads = 0, _polls = 0;

  Machine get machine => widget.machine;

  @override
  void initState() {
    super.initState();
    _read();
  }

  @override
  void didUpdateWidget(ServicesList old) {
    super.didUpdateWidget(old);
    // The account changed: a machine came or went, or a network card was learned.
    if (!identical(old.machine, machine)) _read();
  }

  @override
  void dispose() {
    _next?.cancel();
    super.dispose();
  }

  Future<void> _read() async {
    _next?.cancel();
    if (!machine.lanServices.any((s) => !s.subnet)) return;
    final read = ++_reads;
    try {
      final wake = await AppScope.read(context).core.wakeStatus(machine.id);
      if (!mounted || read != _reads) return;
      setState(() {
        _wake = wake;
        _failed = null;
      });
    } catch (e) {
      if (!mounted || read != _reads) return;
      setState(() => _failed = errorText(e));
    }
    if (_wake.values.any((w) => w.state == 'waiting') && _polls++ < _most) {
      _next = Timer(_every, _read);
    }
  }

  @override
  Widget build(BuildContext context) {
    final services = machine.lanServices;
    if (services.isEmpty &&
        machine.apps.isEmpty &&
        machine.udpAddresses.isEmpty) {
      return EmptyState(
        icon: Icons.lan_outlined,
        title: 'No services yet',
        detail: 'Services are set up in the console.',
        action: OutlinedButton(
          onPressed: () => openConsoleServices(context, machine.id),
          child: const Text('Open console'),
        ),
      );
    }
    return ListView(
      padding: const EdgeInsets.symmetric(vertical: Space.x2),
      children: [
        // Once for the whole list, not under each device.
        if (!machine.online)
          Padding(
            padding: const EdgeInsets.symmetric(
              horizontal: Space.x4,
              vertical: Space.x2,
            ),
            child: Text(
              '${machine.alias} is offline, so its services can’t be reached or woken.',
            ),
          ),
        if (_failed != null && _wake.isEmpty)
          LoadError(what: 'Wake-on-LAN', message: _failed, onRetry: _read),
        if (machine.apps.isNotEmpty) const SectionHeader('Apps'),
        for (final app in machine.apps) _AppRow(app),
        if (machine.udpAddresses.isNotEmpty) const SectionHeader('UDP ports'),
        ..._addresses(
          context,
          computer: machine.udpLocalAddresses,
          phone: machine.udpAddresses,
        ),
        if (services.isNotEmpty &&
            (machine.udpAddresses.isNotEmpty || machine.apps.isNotEmpty))
          const SectionHeader('On its network'),
        for (final s in services)
          if (s.subnet) ...[
            SectionHeader('${s.name} · ${s.target}'),
            if (s.hosts.isEmpty)
              const Padding(
                padding: EdgeInsets.symmetric(horizontal: Space.x4),
                child: Text('No devices found yet.'),
              ),
            for (final h in s.hosts) _HostRow(service: h),
          ] else
            _HostRow(
              service: s,
              wake: _wake[s.id] == null
                  ? null
                  : _Wake(
                      machine: machine,
                      service: s,
                      status: _wake[s.id]!,
                      asking: _asking.contains(s.id),
                      onWake: () => _press(s),
                    ),
            ),
      ],
    );
  }

  Future<void> _press(LanService s) async {
    final core = AppScope.read(context).core;
    final messenger = ScaffoldMessenger.of(context);
    setState(() => _asking.add(s.id));
    try {
      await core.wakeService(s.id);
      _polls = 0;
    } catch (e) {
      showMessageOn(messenger, switch (errorCode(e)) {
        'machine_offline' => _offlineLine(machine, s),
        'no_mac' => _noMacLine(machine, s),
        _ => 'Couldn’t wake ${s.label}. ${errorText(e)}',
      });
    }
    if (!mounted) return;
    await _read();
    if (mounted) setState(() => _asking.remove(s.id));
  }
}

String _offlineLine(Machine m, LanService s) =>
    '${m.alias} is offline, so ${s.label} can’t be reached or woken.';

String _noMacLine(Machine m, LanService s) =>
    'Turn ${s.label} on once so ${m.alias} can learn how to wake it.';

/// The console's Wake section for one host: no dialog; what follows the press is said under the button.
class _Wake extends StatelessWidget {
  const _Wake({
    required this.machine,
    required this.service,
    required this.status,
    required this.asking,
    required this.onWake,
  });

  final Machine machine;
  final LanService service;
  final WakeStatus status;
  final bool asking;
  final VoidCallback onWake;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final muted = text.bodySmall?.copyWith(color: cs.onSurfaceVariant);
    final offline = !machine.online;
    final waiting = asking || status.state == 'waiting';
    final name = service.label;
    return Padding(
      padding: const EdgeInsets.fromLTRB(
        Space.x4,
        Space.x1,
        Space.x4,
        Space.x3,
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          if (status.mac.isEmpty) ...[
            if (!offline) Text(_noMacLine(machine, service), style: muted),
          ] else ...[
            Row(
              children: [
                Expanded(
                  child: Text.rich(
                    TextSpan(
                      text: 'Network card ',
                      children: [
                        TextSpan(text: status.mac, style: AppText.mono()),
                      ],
                    ),
                    style: muted,
                  ),
                ),
                const SizedBox(width: Space.x3),
                OutlinedButton.icon(
                  onPressed: offline || waiting ? null : onWake,
                  icon: const Icon(Icons.power_settings_new, size: 18),
                  label: Text(waiting && !offline ? 'Waking…' : 'Wake'),
                ),
              ],
            ),
          ],
          // Only where Wake was pressed: now, or lately enough that the server still says what became of it.
          if (!offline &&
              status.mac.isNotEmpty &&
              (asking || status.state.isNotEmpty))
            Text(
              'Works only if Wake-on-LAN is on in the device’s settings, usually over a cable.',
              style: muted,
            ),
          if (!offline && status.mac.isNotEmpty && status.state.isNotEmpty) ...[
            const SizedBox(height: Space.x2),
            Semantics(liveRegion: true, child: _result(name, muted)),
          ],
        ],
      ),
    );
  }

  Widget _result(String name, TextStyle? muted) => Column(
    crossAxisAlignment: CrossAxisAlignment.start,
    children: [
      if (status.state == 'waiting')
        Row(
          children: [
            const SizedBox.square(
              dimension: 14,
              child: CircularProgressIndicator(strokeWidth: 2),
            ),
            const SizedBox(width: Space.x2),
            Expanded(child: Text('Checking for $name…', style: muted)),
          ],
        ),
      if (status.state == 'on') Text('$name is on.'),
      if (status.state == 'not_sent') ...[
        Text('${machine.alias} could not send the wake packet.'),
        if (status.error.isNotEmpty) Text(status.error, style: muted),
      ],
      if (status.state == 'no_answer') ...[
        Text('$name did not wake up.'),
        for (final (i, reason) in const [
          'Wake-on-LAN is off in its BIOS/UEFI or system settings (Windows: network adapter, Power Management; NAS: '
              'power settings).',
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
    ],
  );
}

/// The IP rows of a published thing, the computer's first.
List<Widget> _addresses(
  BuildContext context, {
  String? name,
  required List<String> computer,
  required List<String> phone,
}) {
  final vpnOn = AppScope.of(context).vpn.state.phase == VpnPhase.on;
  final phones = phoneMark(vpnOn: vpnOn);
  return [
    if (name != null)
      CopyRow(label: 'Address', value: name, marks: [phones, computerMark]),
    for (final value in computer)
      CopyRow(label: 'Computer IP', value: value, marks: const [computerMark]),
    for (final value in phone)
      CopyRow(label: 'Phone IP', value: value, marks: [phones]),
  ];
}

class _AppRow extends StatelessWidget {
  const _AppRow(this.app);

  final PublishedApp app;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return TapRow(
      onTap: () => copyText(context, app.host, 'address of ${app.name}'),
      trailing: IconButton(
        tooltip: 'Open ${app.name} in browser',
        // As the browser sheet: https once this phone's certificate is installed.
        onPressed: () => openUrl(
          context,
          browserUrl(
            app.host,
            certInstalled: AppScope.of(context).cert.installed,
          ),
        ),
        icon: const Icon(Icons.public, size: 20),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(app.name, maxLines: 1, overflow: TextOverflow.ellipsis),
          Text(app.host, style: AppText.mono().copyWith(color: cs.onSurface)),
          Text(
            'port ${app.port}',
            style: Theme.of(context).textTheme.bodySmall
                ?.copyWith(color: cs.onSurfaceVariant),
          ),
        ],
      ),
    );
  }
}

class _HostRow extends StatelessWidget {
  const _HostRow({required this.service, this.wake});

  final LanService service;
  final Widget? wake;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final host = service.host;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        TapRow(
          trailing: service.opensInBrowser && host != null
              ? IconButton(
                  tooltip: 'Open ${service.label} in browser',
                  onPressed: () => openUrl(context, 'https://$host'),
                  icon: const Icon(Icons.public, size: 20),
                )
              : null,
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(service.label, maxLines: 1, overflow: TextOverflow.ellipsis),
              Text(
                [
                  service.target,
                  if (service.ports.isNotEmpty) portsText(service.ports),
                ].join(' · '),
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
              ),
            ],
          ),
        ),
        ..._addresses(
          context,
          name: host,
          computer: [?service.localAddress],
          phone: [?service.address],
        ),
        ?wake,
      ],
    );
  }
}
