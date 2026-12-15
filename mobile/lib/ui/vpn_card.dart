import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../theme/app_theme.dart';
import '../theme/motion.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/status_dot.dart';

String vpnWord(VpnState s) => switch (s.phase) {
  VpnPhase.off => 'Off',
  VpnPhase.starting => 'Turning on',
  VpnPhase.on => 'On',
  VpnPhase.stopping => 'Turning off',
  VpnPhase.error => 'Couldn’t turn on',
};

/// Turns the VPN on or off from anywhere. The first time, a sheet explains Android's permission dialog;
/// a refused permission explains itself and offers Try again.
Future<void> toggleVpn(BuildContext context) async {
  final models = AppScope.of(context);
  final vpn = models.vpn;
  final turningOn =
      vpn.state.phase == VpnPhase.off || vpn.state.phase == VpnPhase.error;
  models.haptics.selection();
  if (turningOn && !models.settings.vpnExplained) {
    final go = await _explain(context);
    if (go != true || !context.mounted) return;
    models.settings.markVpnExplained();
  }
  final failure = await vpn.toggle();
  if (failure == null || !context.mounted) return;
  if (failure.denied) {
    await _denied(context, failure.message);
  } else {
    showMessage(context, failure.message);
  }
}

Future<bool?> _explain(BuildContext context) => showModalBottomSheet<bool>(
  context: context,
  builder: (sheet) => Padding(
    padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x6),
    child: Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Semantics(
          header: true,
          child: Text(
            'Turn on the VPN',
            style: Theme.of(sheet).textTheme.titleMedium,
          ),
        ),
        const SizedBox(height: Space.x2),
        Text(
          'Android asks for permission to set up a VPN connection. '
          'Paperboat uses it to reach your machines. '
          'Android allows one VPN at a time, so this turns another VPN off.',
          style: Theme.of(sheet).textTheme.bodyMedium
              ?.copyWith(color: Theme.of(sheet).colorScheme.onSurfaceVariant),
        ),
        const SizedBox(height: Space.x4),
        SizedBox(
          width: double.infinity,
          child: FilledButton(
            onPressed: () => Navigator.of(sheet).pop(true),
            child: const Text('Connect'),
          ),
        ),
      ],
    ),
  ),
);

Future<void> _denied(BuildContext context, String message) async {
  final again = await showDialog<bool>(
    context: context,
    builder: (dialog) => AlertDialog(
      title: const Text('VPN permission needed'),
      content: Text(message),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(dialog).pop(false),
          child: const Text('Cancel'),
        ),
        TextButton(
          onPressed: () => Navigator.of(dialog).pop(true),
          child: const Text('Try again'),
        ),
      ],
    ),
  );
  if (again == true && context.mounted) await toggleVpn(context);
}

/// The VPN as a switch at the top of the home screen (Tailscale, NetBird): the whole card turns it on or off,
/// and the state word, address and failures sit under its name. Never colour alone: a dot and a word.
class VpnCard extends StatelessWidget {
  const VpnCard({super.key});

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return ListenableBuilder(
      listenable: models.vpn,
      builder: (context, _) =>
          _Card(state: models.vpn.state, onToggle: () => toggleVpn(context)),
    );
  }
}

class _Card extends StatelessWidget {
  const _Card({required this.state, required this.onToggle});

  final VpnState state;
  final VoidCallback onToggle;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final phase = state.phase;
    final on = phase == VpnPhase.on;
    final busy = phase == VpnPhase.starting || phase == VpnPhase.stopping;
    final failed = phase == VpnPhase.error;
    final wash = on
        ? cs.primaryContainer
        : failed
        ? cs.errorContainer
        : cs.surfaceContainerHighest;
    final dot = on
        ? cs.success
        : busy
        ? cs.warning
        : failed
        ? cs.error
        : null;
    final ink = on
        ? cs.onPrimaryContainer
        : failed
        ? cs.onErrorContainer
        : cs.onSurface;
    final address = state.address;
    return Card(
      color: wash,
      elevation: 0,
      clipBehavior: Clip.antiAlias,
      semanticContainer: false,
      margin: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x2,
      ),
      child: AnimatedSize(
        duration: Motion.of(context, Motion.short4),
        alignment: Alignment.topCenter,
        child: DefaultTextStyle.merge(
          style: TextStyle(color: ink),
          child: Column(
            children: [
              Semantics(
                button: true,
                toggled: on || phase == VpnPhase.starting,
                enabled: phase != VpnPhase.stopping,
                label: 'VPN, ${vpnWord(state)}',
                hint: on ? 'Double tap to turn off' : 'Double tap to turn on',
                excludeSemantics: true,
                onTap: phase == VpnPhase.stopping ? null : onToggle,
                child: InkWell(
                  key: const ValueKey('vpn-card-toggle'),
                  onTap: phase == VpnPhase.stopping ? null : onToggle,
                  child: Container(
                    constraints: const BoxConstraints(minHeight: 72),
                    padding: const EdgeInsets.symmetric(
                      horizontal: Space.x4,
                      vertical: Space.x3,
                    ),
                    child: Row(
                      children: [
                        Expanded(
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Row(
                                children: [
                                  StatusDot(on: on, color: dot),
                                  const SizedBox(width: Space.x2),
                                  Text('VPN', style: text.titleMedium),
                                ],
                              ),
                              const SizedBox(height: 2),
                              Semantics(
                                liveRegion: true,
                                child: AnimatedSwitcher(
                                  duration: Motion.of(context, Motion.short4),
                                  child: Text(
                                    vpnWord(state),
                                    key: ValueKey(phase),
                                    style: text.bodyMedium?.copyWith(
                                      color: failed ? cs.onErrorContainer : ink,
                                    ),
                                  ),
                                ),
                              ),
                              if (phase == VpnPhase.starting)
                                Text(
                                  'Tap to cancel',
                                  style: text.bodySmall?.copyWith(
                                    color: cs.onSurfaceVariant,
                                  ),
                                ),
                            ],
                          ),
                        ),
                        if (busy)
                          SizedBox(
                            width: 24,
                            height: 24,
                            child: CircularProgressIndicator(
                              strokeWidth: 3,
                              color: cs.warning,
                            ),
                          )
                        else
                          // The card is the control; the switch only shows its state.
                          IgnorePointer(
                            child: Switch(value: on, onChanged: (_) {}),
                          ),
                      ],
                    ),
                  ),
                ),
              ),
              if (failed && state.message != null)
                Padding(
                  padding: const EdgeInsets.fromLTRB(
                    Space.x4,
                    0,
                    Space.x4,
                    Space.x3,
                  ),
                  child: Align(
                    alignment: Alignment.centerLeft,
                    child: Semantics(
                      liveRegion: true,
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            state.message!,
                            style: text.bodyMedium?.copyWith(
                              color: cs.onErrorContainer,
                            ),
                          ),
                          TextButton.icon(
                            onPressed: () => copyText(
                              context,
                              state.message!,
                              'error details',
                            ),
                            icon: const Icon(Icons.content_copy),
                            label: const Text('Copy details'),
                          ),
                        ],
                      ),
                    ),
                  ),
                ),
              if (on && state.privateDns != null)
                Padding(
                  padding: const EdgeInsets.fromLTRB(
                    Space.x4,
                    0,
                    Space.x4,
                    Space.x3,
                  ),
                  child: Text(
                    'Private DNS is set to ${state.privateDns}, so machine names won’t resolve. '
                    'Use addresses, or set Private DNS to Automatic in Android settings.',
                    style: text.bodyMedium?.copyWith(color: ink),
                  ),
                ),
              if (on && address != null)
                Padding(
                  padding: const EdgeInsets.only(left: Space.x4),
                  child: Row(
                    children: [
                      Icon(Icons.link, size: 18, color: cs.onSurfaceVariant),
                      const SizedBox(width: Space.x2),
                      Expanded(
                        child: Text(
                          address,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: AppText.mono().copyWith(color: cs.onSurface),
                        ),
                      ),
                      IconButton(
                        tooltip: 'Copy VPN address',
                        onPressed: () =>
                            copyText(context, address, 'VPN address'),
                        icon: const Icon(Icons.content_copy, size: 20),
                      ),
                    ],
                  ),
                ),
            ],
          ),
        ),
      ),
    );
  }
}
