import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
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
          children: _details(
            sheet,
            m,
            models.vpn.state,
            team,
            models.session.account?.id,
          ),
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
      shrinkWrap: true,
      padding: Space.list(sheet),
      children: details(sheet),
    ),
  ),
);

/// "Open in browser": the machine's own page (`<machine>.<domain>`), with its published services and open ports, over
/// https once this phone's certificate is installed. With the VPN off it first offers to turn it on, as a service does.
Future<void> openMachinePage(BuildContext context, Machine machine) {
  final models = AppScope.of(context);
  Future<void> open() => openUrl(
    context,
    browserUrl(machine.dnsName!, certInstalled: models.cert.installed),
  );
  if (models.vpn.state.phase == VpnPhase.on) return open();
  return showSheet<void>(
    context,
    builder: (sheet) => ListenableBuilder(
      listenable: models.vpn,
      builder: (sheet, _) {
        final on = models.vpn.state.phase == VpnPhase.on;
        return SafeArea(
          child: Padding(
            padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x4),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                if (!on) ...[
                  const VpnOffCard(),
                  const SizedBox(height: Space.x3),
                ],
                FilledButton(
                  onPressed: on
                      ? () {
                          Navigator.of(sheet).pop();
                          open();
                        }
                      : null,
                  child: const Text('Open in browser'),
                ),
              ],
            ),
          ),
        );
      },
    ),
  );
}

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
  String? accountId,
) {
  final vpnOn = vpn.phase == VpnPhase.on;
  final now = DateTime.now();
  final os = machineOs(m);
  final phone = phoneMark(vpnOn: vpnOn);
  return [
    Row(
      children: [
        Expanded(child: DetailField('Name', m.alias)),
        if (m.phone == null && m.dnsName != null)
          Flexible(
            child: Align(
              alignment: AlignmentDirectional.centerEnd,
              heightFactor: 1,
              child: Padding(
                padding: const EdgeInsets.only(right: Space.x4),
                child: FilledButton(
                  // The Status line says why an offline machine's page cannot open.
                  onPressed: m.online
                      ? () => openMachinePage(context, m)
                      : null,
                  child: const FittedBox(
                    fit: BoxFit.scaleDown,
                    child: Text('Open in browser', maxLines: 1),
                  ),
                ),
              ),
            ),
          ),
      ],
    ),
    DetailField('Status', machineStatus(m, now, seen: false), dot: m.online),
    DetailField(
      'Owner',
      m.teamOwned
          ? team ?? 'Your team'
          : m.sharedWithYou(accountId)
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
    if (m.phone == null && !m.teamOwned && !m.sharedWithYou(accountId))
      _StopSyncRow(key: ValueKey('stop-sync:${m.id}'), machine: m),
  ];
}

class _StopSyncRow extends StatefulWidget {
  const _StopSyncRow({super.key, required this.machine});

  final Machine machine;

  @override
  State<_StopSyncRow> createState() => _StopSyncRowState();
}

class _StopSyncRowState extends State<_StopSyncRow> {
  ({bool syncing, int version})? _status;
  bool _busy = false;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() async {
    final core = AppScope.read(context).core;
    try {
      final status = await core.configSyncStatus(widget.machine.id);
      if (mounted) setState(() => _status = status);
    } catch (_) {
      if (mounted) setState(() => _status = null);
    }
  }

  Future<void> _stop() async {
    final status = _status;
    final m = widget.machine;
    if (status == null || !status.syncing || _busy) return;
    final sure = await confirm(
      context,
      title: 'Stop syncing ${m.alias}?',
      body: 'Files already on it stay.',
      action: 'Stop syncing',
    );
    if (!sure || !mounted) return;
    final core = AppScope.read(context).core;
    setState(() => _busy = true);
    try {
      await core.stopConfigSync(m.id, status.version);
      if (mounted) {
        setState(() => _status = (syncing: false, version: status.version));
      }
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final status = _status;
    if (status == null || !status.syncing) return const SizedBox.shrink();
    return NavRow(
      icon: Icons.sync_disabled_outlined,
      title: 'Stop syncing',
      opens: false,
      onTap: _busy ? null : _stop,
    );
  }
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
