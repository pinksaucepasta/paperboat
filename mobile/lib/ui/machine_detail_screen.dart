import 'package:flutter/material.dart';
import 'package:phosphor_flutter/phosphor_flutter.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/machines_model.dart';
import '../theme/tokens.dart';
import '../widgets/copy.dart';
import '../widgets/skeleton.dart';
import '../widgets/states.dart';
import '../widgets/status_dot.dart';
import '../widgets/tap_row.dart';
import 'files/transfer_row.dart';
import 'format.dart';
import 'terminal/terminal_screen.dart';

/// One machine: its terminals, sending files, and its names to copy.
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
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    final transfers = [
      for (final tr in models.files.transfers)
        if (tr.machineId == machine.id) tr,
    ];
    return ListView(
      children: [
        Padding(
          padding: const EdgeInsets.all(Space.x4),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(machine.alias, style: text.headlineSmall),
              const SizedBox(height: Space.x2),
              Wrap(
                crossAxisAlignment: WrapCrossAlignment.center,
                spacing: Space.x2,
                children: [
                  StatusDot(on: machine.online),
                  Text(
                    machineStatus(machine, DateTime.now()),
                    style: text.bodyMedium?.copyWith(color: t.mutedForeground),
                  ),
                  if (machine.platform.isNotEmpty)
                    Text(
                      platformName(machine.platform),
                      style: text.bodyMedium?.copyWith(
                        color: t.mutedForeground,
                      ),
                    ),
                ],
              ),
            ],
          ),
        ),
        if (machine.canTerminal) _Terminals(machine: machine),
        if (machine.canReceiveFiles) ...[
          _Heading('Files'),
          Padding(
            padding: const EdgeInsets.all(Space.x4),
            child: Align(
              alignment: Alignment.centerLeft,
              child: FilledButton.icon(
                onPressed: machine.online
                    ? () => _send(context, machine)
                    : null,
                icon: const PhosphorIcon(
                  PhosphorIconsRegular.paperPlaneTilt,
                  size: 20,
                ),
                label: const Text('Send files'),
              ),
            ),
          ),
          for (final tr in transfers)
            TransferRow(transfer: tr, machineName: machine.alias),
        ],
        _Heading('Names'),
        if (machine.dnsName != null)
          CopyRow(label: 'Name', value: machine.dnsName!),
        if (machine.address != null)
          CopyRow(label: 'Address', value: machine.address!),
        if (machine.localAddress != null)
          CopyRow(label: 'Local address', value: machine.localAddress!),
        if (machine.dnsName != null) _Browser(machine: machine),
        const SizedBox(height: Space.x8),
      ],
    );
  }

  Future<void> _send(BuildContext context, Machine machine) async {
    final models = AppScope.of(context);
    try {
      final files = await models.files.pick();
      if (files.isEmpty || !context.mounted) return;
      await models.files.send(machine, files);
      if (context.mounted) showMessage(context, 'Sending to ${machine.alias}');
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }
}

class _Heading extends StatelessWidget {
  const _Heading(this.title);

  final String title;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    return Container(
      width: double.infinity,
      color: t.surface,
      padding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x3,
      ),
      child: Semantics(
        header: true,
        child: Text(title, style: Theme.of(context).textTheme.titleMedium),
      ),
    );
  }
}

/// "Open in browser" for the machine's name, available while the VPN is on.
class _Browser extends StatelessWidget {
  const _Browser({required this.machine});

  final Machine machine;

  Future<void> _open(BuildContext context, AppModels models) async {
    try {
      await models.core.openBrowser('http://${machine.dnsName}');
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final on = models.vpn.state.phase == VpnPhase.on;
    final t = Tokens.of(context);
    return Padding(
      padding: const EdgeInsets.all(Space.x4),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          OutlinedButton.icon(
            onPressed: on ? () => _open(context, models) : null,
            icon: const PhosphorIcon(PhosphorIconsRegular.globe, size: 20),
            label: const Text('Open in browser'),
          ),
          if (!on) ...[
            const SizedBox(height: Space.x2),
            Text(
              'Turn on the VPN to open this machine in a browser.',
              style: Theme.of(context).textTheme.bodySmall
                  ?.copyWith(color: t.mutedForeground),
            ),
          ],
        ],
      ),
    );
  }
}

/// Terminal sessions on the machine: open one or start a new one.
class _Terminals extends StatefulWidget {
  const _Terminals({required this.machine});

  final Machine machine;

  @override
  State<_Terminals> createState() => _TerminalsState();
}

class _TerminalsState extends State<_Terminals> {
  LoadState _state = LoadState.loading;
  List<TerminalSession> _sessions = const [];
  String? _error;

  @override
  void initState() {
    super.initState();
    _fetch();
  }

  @override
  void didUpdateWidget(_Terminals old) {
    super.didUpdateWidget(old);
    if (!old.machine.online && widget.machine.online) {
      _state = LoadState.loading;
      _fetch();
    }
  }

  void _reload() {
    setState(() => _state = LoadState.loading);
    _fetch();
  }

  Future<void> _fetch() async {
    if (!widget.machine.online) return;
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

  Future<void> _openTerminal({String? sessionId}) async {
    await Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => TerminalScreen(
          machineId: widget.machine.id,
          sessionId: sessionId,
          newSession: sessionId == null,
        ),
      ),
    );
    if (mounted) _reload();
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final machine = widget.machine;
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    final muted = text.bodyMedium?.copyWith(color: t.mutedForeground);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        _Heading('Terminal'),
        Padding(
          padding: const EdgeInsets.all(Space.x4),
          child: Align(
            alignment: Alignment.centerLeft,
            child: FilledButton.icon(
              onPressed: machine.online ? () => _openTerminal() : null,
              icon: const PhosphorIcon(
                PhosphorIconsRegular.terminalWindow,
                size: 20,
              ),
              label: const Text('New terminal'),
            ),
          ),
        ),
        if (!machine.online)
          Padding(
            padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x4),
            child: Text('${machine.alias} is offline', style: muted),
          )
        else
          switch (_state) {
            LoadState.loading => const Padding(
              padding: EdgeInsets.all(Space.x4),
              child: Skeleton(height: 16),
            ),
            LoadState.failed => SizedBox(
              height: 160,
              child: LoadError(
                what: 'terminals',
                message: _error,
                onRetry: _reload,
              ),
            ),
            LoadState.ready => Column(
              children: [
                for (final s in _sessions)
                  TapRow(
                    onTap: () => _openTerminal(sessionId: s.id),
                    child: Row(
                      children: [
                        Expanded(
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Text(s.name, style: text.titleMedium),
                              Text(
                                _sessionNote(models, s),
                                style: text.bodySmall?.copyWith(
                                  color: t.mutedForeground,
                                ),
                              ),
                            ],
                          ),
                        ),
                        PhosphorIcon(
                          PhosphorIconsRegular.caretRight,
                          size: 18,
                          color: t.mutedForeground,
                        ),
                      ],
                    ),
                  ),
              ],
            ),
          },
      ],
    );
  }

  String _sessionNote(AppModels models, TerminalSession s) {
    final open = models.terminals.isOpen(widget.machine.id, s.id);
    final viewers = s.attached == 1 ? '1 viewing' : '${s.attached} viewing';
    return open ? 'Open on this phone · $viewers' : viewers;
  }
}
