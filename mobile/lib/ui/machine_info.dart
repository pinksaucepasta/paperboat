import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../theme/space.dart';
import '../widgets/address_marks.dart';
import '../widgets/copy.dart';
import '../widgets/nav_row.dart';
import '../widgets/sheets.dart';
import '../widgets/status_dot.dart';
import 'format.dart';
import 'machine_icon_sheet.dart';
import 'open_url.dart';
import 'rename_dialog.dart';
import 'vpn_card.dart';

/// Everything about [machine], from the ⋮ menu and its page: status, owner, addresses, OS, version, ids, as the console's
/// Details. A field the core did not send is left out.
Future<void> showMachineDetails(BuildContext context, Machine machine) {
  final models = AppScope.of(context);
  // As tall as what it shows, up to the screen, so nothing in it has to be scrolled to.
  return showSheet<void>(
    context,
    builder: (_) => ListenableBuilder(
      listenable: Listenable.merge([models.machines, models.vpn]),
      builder: (sheet, _) {
        final m = models.machines.byId(machine.id) ?? machine;
        final team = models.workspace.current?.name;
        return ListView(
          shrinkWrap: true,
          padding: Space.list(sheet),
          children: _details(sheet, m, models.vpn.state, team),
        );
      },
    ),
  );
}

Future<void> showDetailsSheet(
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

/// Opens the machine's own page (`<machine>.<domain>`): its published services and open ports. https once this
/// phone's certificate is installed.
Future<void> openMachinePage(BuildContext context, Machine machine) => openUrl(
  context,
  browserUrl(
    machine.dnsName!,
    certInstalled: AppScope.read(context).cert.installed,
  ),
);

/// "Linux arm64"; empty when the machine did not say.
String machineOs(Machine m) => [
  if (m.platform.isNotEmpty) platformName(m.platform),
  ?m.architecture,
  if ((m.phone?.osVersion ?? '').isNotEmpty) m.phone!.osVersion,
].join(' ');

List<Widget> _details(
  BuildContext context,
  Machine m,
  VpnState vpn,
  String? team,
) {
  final vpnOn = vpn.phase == VpnPhase.on;
  final now = DateTime.now();
  final os = machineOs(m);
  final phone = phoneMark(vpnOn: vpnOn);
  return [
    DetailField('Name', m.alias),
    DetailField('Status', machineStatus(m, now, seen: false), dot: m.online),
    DetailField(
      'Owner',
      m.teamOwned
          ? team ?? 'Your team'
          : m.shared
          ? 'Shared with you'
          : 'You',
    ),
    if (m.dnsName != null)
      CopyRow(
        label: 'Address',
        value: m.dnsName!,
        marks: [phone, computerMark],
      ),
    if (m.localAddress != null)
      CopyRow(
        label: 'Computer IP',
        value: m.localAddress!,
        marks: const [computerMark],
      ),
    if (m.address != null)
      CopyRow(label: 'App IP', value: m.address!, marks: [phone]),
    // The phone in hand has no address in the list: the VPN gives it one.
    if (m.phone?.own == true && vpn.address != null)
      CopyRow(label: 'App IP', value: vpn.address!, marks: [phone]),
    if (m.phone == null && m.dnsName != null)
      Padding(
        padding: const EdgeInsets.symmetric(
          horizontal: Space.x4,
          vertical: Space.x2,
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            if (m.online && !vpnOn) ...[
              const VpnOffCard(),
              const SizedBox(height: Space.x3),
            ],
            FilledButton(
              // The Status line says why an offline machine's page cannot open.
              onPressed: m.online && vpnOn
                  ? () => openMachinePage(context, m)
                  : null,
              child: const Text('Open in browser'),
            ),
          ],
        ),
      ),
    if (os.isNotEmpty) DetailField('OS', os),
    if ((m.phone?.model ?? '').isNotEmpty) DetailField('Model', m.phone!.model),
    if (m.version != null) CopyRow(label: 'Version', value: m.version!),
    if (m.workspaceRoot != null)
      CopyRow(label: 'Home folder', value: m.workspaceRoot!),
    if (m.enrolledAt != null)
      DetailField('Added', relativeTime(m.enrolledAt!, now)),
    if (!m.online && m.lastSeenAt != null)
      DetailField('Last seen', relativeTime(m.lastSeenAt!, now)),
    if (m.tags.isNotEmpty)
      DetailField(
        'Tags',
        m.tags.map((t) => t.replaceFirst('tag:', '')).join(', '),
      ),
    CopyRow(label: 'Machine ID', value: m.id),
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

class DetailField extends StatelessWidget {
  const DetailField(
    this.label,
    this.value, {
    super.key,
    this.dot,
    this.dotColor,
  });

  final String label;
  final String value;

  /// The online dot before the value; null for none.
  final bool? dot;
  final Color? dotColor;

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
                    StatusDot(on: dot!, color: dotColor),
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
