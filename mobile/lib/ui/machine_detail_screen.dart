import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/machines_model.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';
import '../widgets/section_header.dart';
import '../widgets/skeleton.dart';
import '../widgets/states.dart';
import '../widgets/status_dot.dart';
import '../widgets/tap_row.dart';
import 'browser_sheet.dart';
import 'files/transfer_row.dart';
import 'format.dart';
import 'machine_actions.dart';
import 'machine_links.dart';

/// One machine: its terminal, files and browser links, its names, and, when something is not available, why
/// and what to do about it.
class MachineDetailScreen extends StatelessWidget {
  const MachineDetailScreen({super.key, required this.machineId});

  final String machineId;

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return ListenableBuilder(
      listenable: Listenable.merge([models.machines, models.vpn, models.files]),
      builder: (context, _) {
        final machine = models.machines.byId(machineId);
        return Scaffold(
          appBar: AppBar(title: Text(machine?.alias ?? '')),
          body: machine == null
              ? const Center(child: Text('This machine is no longer listed.'))
              : FocusTraversalGroup(child: _Body(machine: machine)),
        );
      },
    );
  }
}

class _Body extends StatelessWidget {
  const _Body({required this.machine});

  final Machine machine;

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final transfers = [
      for (final tr in models.files.transfers)
        if (tr.machineId == machine.id) tr,
    ];
    const gap = SizedBox(height: Space.x3);
    return ListView(
      padding: const EdgeInsets.only(bottom: Space.x8),
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(
            Space.x4,
            Space.x2,
            Space.x4,
            Space.x2,
          ),
          child: Wrap(
            crossAxisAlignment: WrapCrossAlignment.center,
            spacing: Space.x2,
            children: [
              StatusDot(on: machine.online),
              Text(
                machineStatus(machine, DateTime.now()),
                style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
              ),
              if (machine.platform.isNotEmpty)
                Text(
                  platformName(machine.platform),
                  style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
                ),
            ],
          ),
        ),
        if (!machine.online)
          Padding(
            padding: const EdgeInsets.all(Space.x4),
            child: _Why(machine: machine, why: Blocked.offline, files: false),
          )
        else ...[
          const SectionHeader('Terminal'),
          if (machine.terminalWhy == Blocked.none) ...[
            Padding(
              padding: const EdgeInsets.fromLTRB(
                Space.x4,
                Space.x2,
                Space.x4,
                0,
              ),
              child: SizedBox(
                width: double.infinity,
                child: FilledButton.icon(
                  onPressed: () => openTerminal(context, machine),
                  icon: const Icon(Icons.terminal, size: 20),
                  label: const Text('Open terminal'),
                ),
              ),
            ),
            _Sessions(machine: machine),
          ] else
            Padding(
              padding: const EdgeInsets.fromLTRB(
                Space.x4,
                Space.x2,
                Space.x4,
                0,
              ),
              child: _Why(
                machine: machine,
                why: machine.terminalWhy,
                files: false,
              ),
            ),
          const SectionHeader('Files'),
          Padding(
            padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
            child: machine.filesWhy == Blocked.none
                ? SizedBox(
                    width: double.infinity,
                    child: OutlinedButton.icon(
                      onPressed: () => sendFilesTo(context, machine),
                      icon: const Icon(Icons.send, size: 20),
                      label: const Text('Send files'),
                    ),
                  )
                : _Why(machine: machine, why: machine.filesWhy, files: true),
          ),
          if (machine.filesWhy == Blocked.none) gap,
          for (final tr in transfers)
            TransferRow(transfer: tr, machineName: machine.alias),
          const SectionHeader('Browser'),
          Padding(
            padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
            child: SizedBox(
              width: double.infinity,
              child: OutlinedButton.icon(
                onPressed: () => showBrowserSheet(context, machine),
                icon: const Icon(Icons.public, size: 20),
                label: const Text('Open in browser'),
              ),
            ),
          ),
        ],
        MachineLinksSections(machineId: machine.id),
        const SectionHeader('Names'),
        if (machine.dnsName != null)
          CopyRow(label: 'Name', value: machine.dnsName!),
        if (machine.address != null)
          CopyRow(label: 'Address', value: machine.address!),
        if (machine.localAddress != null)
          CopyRow(label: 'Local address', value: machine.localAddress!),
      ],
    );
  }
}

/// A [ReasonCard] for a blocked feature, in the console's words.
class _Why extends StatelessWidget {
  const _Why({required this.machine, required this.why, required this.files});

  final Machine machine;
  final Blocked why;
  final bool files;

  @override
  Widget build(BuildContext context) {
    final text = blockedText(machine, why, what: files ? 'files' : 'terminal');
    return ReasonCard(
      icon: why == Blocked.offline ? Icons.cloud_off : Icons.lock_outline,
      title: text.title,
      fix: text.fix,
    );
  }
}

/// Terminal sessions already running on the machine: open one, or start a new one.
class _Sessions extends StatefulWidget {
  const _Sessions({required this.machine});

  final Machine machine;

  @override
  State<_Sessions> createState() => _SessionsState();
}

class _SessionsState extends State<_Sessions> {
  LoadState _state = LoadState.loading;
  List<TerminalSession> _sessions = const [];
  String? _error;

  @override
  void initState() {
    super.initState();
    _fetch();
  }

  void _reload() {
    setState(() => _state = LoadState.loading);
    _fetch();
  }

  Future<void> _fetch() async {
    try {
      final sessions = await AppScope.read(context).core
          .terminalSessions(widget.machine.id);
      if (!mounted) return;
      setState(() {
        _sessions = sessions;
        _state = LoadState.ready;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _error = errorText(e);
        _state = LoadState.failed;
      });
    }
  }

  Future<void> _open({String? sessionId, bool newSession = false}) async {
    await openTerminal(
      context,
      widget.machine,
      sessionId: sessionId,
      newSession: newSession,
    );
    if (mounted) _reload();
  }

  String _note(AppModels models, TerminalSession s) {
    final open = models.terminals.isOpen(widget.machine.id, s.id);
    final viewers = s.attached == 1 ? '1 viewing' : '${s.attached} viewing';
    return open ? 'Open on this device · $viewers' : viewers;
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return switch (_state) {
      LoadState.loading => const Padding(
        padding: EdgeInsets.all(Space.x4),
        child: Skeleton(height: 16),
      ),
      LoadState.failed => SizedBox(
        height: 160,
        child: LoadError(what: 'terminals', message: _error, onRetry: _reload),
      ),
      LoadState.ready => Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(Space.x4, Space.x4, Space.x2, 0),
            child: Row(
              children: [
                Expanded(
                  child: Semantics(
                    header: true,
                    child: Text(
                      _sessions.isEmpty ? 'No sessions running' : 'Sessions',
                      style: text.titleSmall?.copyWith(
                        color: cs.onSurfaceVariant,
                      ),
                    ),
                  ),
                ),
                TextButton.icon(
                  onPressed: () => _open(newSession: true),
                  icon: const Icon(Icons.add, size: 18),
                  label: const Text('New terminal'),
                ),
              ],
            ),
          ),
          for (final s in _sessions)
            TapRow(
              onTap: () => _open(sessionId: s.id),
              child: Row(
                children: [
                  Expanded(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text(
                          s.name,
                          style: AppText.mono().copyWith(color: cs.onSurface),
                        ),
                        if (s.title != null)
                          Text(
                            s.title!,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: text.bodySmall,
                          ),
                        Text(
                          _note(models, s),
                          style: text.bodySmall?.copyWith(
                            color: cs.onSurfaceVariant,
                          ),
                        ),
                      ],
                    ),
                  ),
                  Icon(
                    Icons.chevron_right,
                    size: 18,
                    color: cs.onSurfaceVariant,
                  ),
                ],
              ),
            ),
        ],
      ),
    };
  }
}
