import 'dart:async';

import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/sheets.dart';

/// New service on [machine], as the console's dialog (console/components/services/publish-dialog.tsx): a port of the
/// machine (App), a device or a network near it, or the machine itself as an exit node. Offered only to who manages the
/// machine; the server decides again, and its sentence is shown when it refuses.
Future<void> showNewService(BuildContext context, Machine machine) =>
    showSheet<void>(context, builder: (_) => _NewService(machine.id));

enum _Kind {
  port('App'),
  host('Device'),
  subnet('Network'),
  exit('Exit node');

  const _Kind(this.label);

  final String label;
}

/// The console's usual names for a port (console/lib/services.ts defaultAppName).
const _usualApps = {
  22: 'ssh',
  80: 'web',
  443: 'web',
  445: 'smb',
  1883: 'mqtt',
  2283: 'immich',
  3306: 'mysql',
  3389: 'rdp',
  5432: 'postgres',
  5900: 'vnc',
  6379: 'redis',
  8096: 'jellyfin',
  8123: 'home-assistant',
  8384: 'syncthing',
  11434: 'ollama',
  27017: 'mongodb',
  32400: 'plex',
};

final _namePattern = RegExp(r'^(?!\d+$)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$');

class _NewService extends StatefulWidget {
  const _NewService(this.machineId);

  final String machineId;

  @override
  State<_NewService> createState() => _NewServiceState();
}

class _NewServiceState extends State<_NewService> {
  final _port = TextEditingController();
  final _name = TextEditingController();
  final _target = TextEditingController();
  final _ports = TextEditingController();
  _Kind _kind = _Kind.port;
  bool _busy = false;
  String? _error;

  @override
  void dispose() {
    for (final c in [_port, _name, _target, _ports]) {
      c.dispose();
    }
    super.dispose();
  }

  void _changed([String? _]) => setState(() => _error = null);

  int get _portNumber {
    final n = int.tryParse(_port.text) ?? 0;
    return n >= 1 && n <= 65535 ? n : 0;
  }

  String get _typedName => _name.text.trim().toLowerCase();

  String get _appName =>
      _portNumber == 0 ? '' : _usualApps[_portNumber] ?? 'app-$_portNumber';

  bool get _ready {
    if (_kind == _Kind.exit) return true;
    if (_typedName.isNotEmpty && !_namePattern.hasMatch(_typedName)) {
      return false;
    }
    return _kind == _Kind.port
        ? _portNumber != 0
        : _target.text.trim().isNotEmpty;
  }

  Future<void> _submit(Machine machine) async {
    if (_busy || !_ready) return;
    final stop = _kind == _Kind.exit && machine.exitNodeOffered;
    if (stop &&
        !await confirm(
          context,
          title: 'Stop offering ${machine.alias} as an exit node?',
          body:
              'Whoever browses through it has no internet until they turn it '
              'off.',
          action: 'Stop offering',
        )) {
      return;
    }
    if (!mounted) return;
    final models = AppScope.read(context);
    final messenger = ScaffoldMessenger.of(context);
    setState(() => _busy = true);
    try {
      final String done;
      SnackBarAction? copy;
      if (_kind == _Kind.exit) {
        await models.core.setExitOffer(machine.id, !stop);
        done = stop
            ? '${machine.alias} is no longer an exit node'
            : '${machine.alias} is now an exit node';
      } else {
        final app = _kind == _Kind.port;
        final address = await models.core.publishService(
          machine.id,
          kind: _kind.name,
          name: _typedName.isEmpty && app ? _appName : _typedName,
          port: app ? _portNumber : 0,
          target: app ? '' : _target.text.trim(),
          ports: _kind == _Kind.host ? _ports.text.trim() : '',
        );
        done = 'Published $address';
        copy = SnackBarAction(
          label: 'Copy',
          onPressed: () =>
              unawaited(Clipboard.setData(ClipboardData(text: address))),
        );
      }
      unawaited(models.machines.load(silent: true));
      if (mounted) Navigator.of(context).pop();
      showMessageOn(messenger, done, action: copy);
    } catch (e) {
      if (!mounted) return showMessageOn(messenger, errorText(e));
      setState(() {
        _busy = false;
        _error = errorText(e);
      });
    }
  }

  Widget _field(
    TextEditingController controller,
    String label, {
    String? hint,
    String? helper,
    String? error,
    TextInputType? keyboard,
    bool autofocus = false,
  }) => TextField(
    controller: controller,
    autofocus: autofocus,
    autocorrect: false,
    enableSuggestions: false,
    readOnly: _busy,
    keyboardType: keyboard,
    textInputAction: TextInputAction.next,
    style: AppText.mono(),
    onChanged: _changed,
    decoration: InputDecoration(
      border: const OutlineInputBorder(),
      labelText: label,
      hintText: hint,
      floatingLabelBehavior: hint == null ? null : FloatingLabelBehavior.always,
      helperText: helper,
      helperMaxLines: 2,
      errorText: error,
      errorMaxLines: 3,
    ),
  );

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final muted = text.bodyMedium?.copyWith(color: cs.onSurfaceVariant);
    return ListenableBuilder(
      listenable: models.machines,
      builder: (context, _) {
        final machine = models.machines.byId(widget.machineId);
        if (machine == null || !machine.canManage) {
          return Padding(
            padding: const EdgeInsets.all(Space.x6),
            child: Text(
              machine == null
                  ? 'This machine is no longer listed.'
                  : 'You can’t manage ${machine.alias}.',
            ),
          );
        }
        final domain = models.machines.localDomain;
        final offered = machine.exitNodeOffered;
        final nameError =
            _typedName.isNotEmpty && !_namePattern.hasMatch(_typedName)
            ? 'Use lowercase letters, digits and dashes. Not only digits.'
            : null;
        final name = _field(
          _name,
          'Name',
          // Only a name that will be used shows in the empty field: an example would read as filled in.
          hint: _kind == _Kind.port && _appName.isNotEmpty ? _appName : null,
          error: nameError,
        );
        final shown = _typedName.isNotEmpty
            ? _typedName
            : (_kind == _Kind.port && _appName.isNotEmpty
                  ? _appName
                  : '<name>');
        return SingleChildScrollView(
          padding: EdgeInsets.fromLTRB(
            Space.x4,
            0,
            Space.x4,
            Space.x4 +
                MediaQuery.viewInsetsOf(context).bottom +
                MediaQuery.viewPaddingOf(context).bottom,
          ),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Semantics(
                header: true,
                child: Text(
                  'New service on ${machine.alias}',
                  style: text.titleMedium,
                ),
              ),
              const SizedBox(height: Space.x4),
              SegmentedButton<_Kind>(
                showSelectedIcon: false,
                style: const ButtonStyle(
                  padding: WidgetStatePropertyAll(
                    EdgeInsets.symmetric(horizontal: Space.x1),
                  ),
                ),
                segments: [
                  for (final k in _Kind.values)
                    ButtonSegment(
                      value: k,
                      label: Text(k.label, maxLines: 1, softWrap: false),
                    ),
                ],
                selected: {_kind},
                onSelectionChanged: _busy
                    ? null
                    : (chosen) {
                        models.haptics.selection();
                        for (final c in [_port, _name, _target, _ports]) {
                          c.clear();
                        }
                        _kind = chosen.single;
                        _changed();
                      },
              ),
              const SizedBox(height: Space.x4),
              if (_kind == _Kind.port) ...[
                _field(
                  _port,
                  'Port',
                  keyboard: TextInputType.number,
                  error: _port.text.isNotEmpty && _portNumber == 0
                      ? 'A port is a number from 1 to 65535.'
                      : null,
                ),
                const SizedBox(height: Space.x3),
                name,
              ],
              if (_kind == _Kind.host || _kind == _Kind.subnet) ...[
                _field(
                  _target,
                  _kind == _Kind.host ? 'IP or DNS name' : 'Range',
                  helper: _kind == _Kind.host
                      ? 'Like 192.168.1.20'
                      : 'Like 192.168.1.0/24',
                  keyboard: TextInputType.url,
                ),
                const SizedBox(height: Space.x3),
                name,
                if (_kind == _Kind.host) ...[
                  const SizedBox(height: Space.x3),
                  _field(
                    _ports,
                    'Ports',
                    helper:
                        'Optional, like 22, 80, 53/udp. Common ones are found',
                  ),
                ],
              ],
              if (_kind == _Kind.exit)
                Text(
                  [
                    offered
                        ? '${machine.alias} is already an exit node.'
                        : 'Browse the internet through ${machine.alias}, wherever you are.',
                    if (!machine.online)
                      '${machine.alias} is offline. It works once it is back.',
                  ].join(' '),
                  style: muted,
                )
              else if (domain != null) ...[
                const SizedBox(height: Space.x3),
                Text(
                  _kind == _Kind.subnet
                      ? 'Address: one for each device'
                      : 'Address: $shown.${machine.alias}.$domain',
                  style: muted,
                ),
              ],
              if (_error != null) ...[
                const SizedBox(height: Space.x3),
                Text(
                  _error!,
                  style: text.bodyMedium?.copyWith(color: cs.error),
                ),
              ],
              const SizedBox(height: Space.x4),
              // As a dialog's actions: one under the other when large text leaves no room side by side.
              OverflowBar(
                alignment: MainAxisAlignment.end,
                overflowAlignment: OverflowBarAlignment.end,
                spacing: Space.x2,
                children: [
                  TextButton(
                    onPressed: () => Navigator.of(context).pop(),
                    child: const Text('Cancel'),
                  ),
                  FilledButton(
                    onPressed: _busy || !_ready ? null : () => _submit(machine),
                    child: Text(switch ((_kind, offered, _busy)) {
                      (_Kind.exit, true, false) => 'Stop offering',
                      (_Kind.exit, true, true) => 'Stopping…',
                      (_Kind.exit, false, false) => 'Offer as exit node',
                      (_Kind.exit, false, true) => 'Offering…',
                      (_, _, false) => 'Publish',
                      (_, _, true) => 'Publishing…',
                    }),
                  ),
                ],
              ),
            ],
          ),
        );
      },
    );
  }
}
