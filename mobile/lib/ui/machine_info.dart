import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/nav_row.dart';
import '../widgets/sheets.dart';
import '../widgets/status_dot.dart';
import 'format.dart';
import 'machine_icon_sheet.dart';
import 'rename_dialog.dart';

/// Everything about [machine], from the ⋮ menu and its page: status, owner, addresses, OS, version, ids, as the console's
/// Details. A field the core did not send is left out.
Future<void> showMachineDetails(BuildContext context, Machine machine) {
  final models = AppScope.of(context);
  return _showDetails(
    context,
    listenable: Listenable.merge([models.machines, models.vpn]),
    details: (sheet) {
      final m = models.machines.byId(machine.id) ?? machine;
      return [
        _Title(m.alias),
        ..._details(sheet, m, vpnOn: models.vpn.state.phase == VpnPhase.on),
      ];
    },
  );
}

/// The same for the phone in hand.
Future<void> showPhoneDetails(BuildContext context) {
  final models = AppScope.of(context);
  return _showDetails(
    context,
    listenable: Listenable.merge([models.session, models.vpn]),
    details: (sheet) {
      final session = models.session;
      final address = models.vpn.state.address;
      final info = session.appInfo;
      return [
        _Title(session.deviceName),
        _Field(
          'Status',
          session.online ? 'Connected' : 'Offline',
          dot: session.online,
        ),
        const _Field('Owner', 'You'),
        if (address != null) CopyRow(label: 'VPN address', value: address),
        const _Field('OS', 'Android'),
        if (info != null) ...[
          _Field('Model', info.deviceName),
          CopyRow(label: 'Version', value: '${info.version} (${info.build})'),
        ],
        NavRow(
          icon: Icons.edit_outlined,
          title: 'Rename',
          opens: false,
          onTap: () => showRenameDevice(sheet),
        ),
      ];
    },
  );
}

/// The name heads the list and not the sheet, whose title is fixed: a rename shows at once.
Future<void> _showDetails(
  BuildContext context, {
  required Listenable listenable,
  required List<Widget> Function(BuildContext sheet) details,
}) => showListSheet<void>(
  context,
  builder: (_, controller) => ListenableBuilder(
    listenable: listenable,
    builder: (sheet, _) => ListView(
      controller: controller,
      padding: Space.list(sheet),
      children: details(sheet),
    ),
  ),
);

/// "Linux arm64"; empty when the machine did not say.
String machineOs(Machine m) => [
  if (m.platform.isNotEmpty) platformName(m.platform),
  ?m.architecture,
].join(' ');

List<Widget> _details(BuildContext context, Machine m, {required bool vpnOn}) {
  final now = DateTime.now();
  final os = machineOs(m);
  // Where each address opens, as icons: the name on both, the VPN address on this phone (VPN on), the local one only on
  // a computer running pb (it is that computer's loopback).
  final phone = _Mark(
    Icons.smartphone,
    vpnOn
        ? 'Works on this phone with the VPN on'
        : 'Works on this phone with the VPN on. The VPN is off',
    dim: !vpnOn,
  );
  const computer = _Mark(Icons.computer, 'Works on a computer with pb');
  return [
    _Field('Status', machineStatus(m, now), dot: m.online),
    _Field('Owner', m.shared ? 'Shared with you' : 'You'),
    if (m.dnsName != null)
      CopyRow(label: 'Address', value: m.dnsName!, marks: [phone, computer]),
    if (m.address != null)
      CopyRow(label: 'IP', value: m.address!, marks: [phone]),
    if (m.localAddress != null)
      CopyRow(
        label: 'Local address',
        value: m.localAddress!,
        marks: const [computer],
      ),
    if (os.isNotEmpty) _Field('OS', os),
    if (m.version != null) CopyRow(label: 'Version', value: m.version!),
    if (m.workspaceRoot != null)
      CopyRow(label: 'Workspace', value: m.workspaceRoot!),
    if (m.enrolledAt != null) _Field('Added', relativeTime(m.enrolledAt!, now)),
    if (m.tags.isNotEmpty) _Field('Tags', m.tags.join(', ')),
    CopyRow(label: 'Machine ID', value: m.id),
    if (m.publicIdentityKey != null)
      CopyRow(label: 'Identity key', value: m.publicIdentityKey!),
    if (m.canManage) ...[
      NavRow(
        icon: Icons.edit_outlined,
        title: 'Rename',
        opens: false,
        onTap: () => showRenameMachine(context, m),
      ),
      NavRow(
        icon: Icons.category_outlined,
        title: 'Change icon',
        onTap: () => showMachineIconSheet(context, m),
      ),
    ],
  ];
}

class _Title extends StatelessWidget {
  const _Title(this.name);

  final String name;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x2),
    child: Semantics(
      header: true,
      child: Text(name, style: Theme.of(context).textTheme.titleMedium),
    ),
  );
}

class _Field extends StatelessWidget {
  const _Field(this.label, this.value, {this.dot});

  final String label;
  final String value;

  /// The online dot before the value; null for none.
  final bool? dot;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Padding(
      padding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x2,
      ),
      child: Align(
        alignment: Alignment.centerLeft,
        child: MergeSemantics(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(
                label,
                style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
              ),
              Row(
                children: [
                  if (dot != null) ...[
                    StatusDot(on: dot!),
                    const SizedBox(width: Space.x2),
                  ],
                  Flexible(child: Text(value, style: text.bodyMedium)),
                ],
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// Where an address works, next to its label: [hint] is read out, and shows on a long press.
class _Mark extends StatelessWidget {
  const _Mark(this.icon, this.hint, {this.dim = false});

  final IconData icon;
  final String hint;
  final bool dim;

  @override
  Widget build(BuildContext context) {
    final ink = Theme.of(context).colorScheme.onSurfaceVariant;
    return Padding(
      padding: const EdgeInsets.only(left: Space.x2),
      child: Tooltip(
        message: hint,
        child: Icon(
          icon,
          size: 16,
          color: dim ? ink.withValues(alpha: 0.35) : ink,
        ),
      ),
    );
  }
}
