import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../theme/motion.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';
import '../widgets/sheets.dart';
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

Future<bool?> _explain(BuildContext context) => showSheet<bool>(
  context,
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
            child: const Text('Turn on'),
          ),
        ),
      ],
    ),
  ),
);

Future<void> _denied(BuildContext context, String message) async {
  final again = await showAppDialog<bool>(
    context,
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
    // Neutral in every state: a status dot never sits on a coloured ground, the dot and the words carry the state.
    final wash = cs.surfaceContainerHighest;
    final dot = on
        ? cs.success
        : busy
        ? cs.warning
        : failed
        ? cs.error
        : null;
    final ink = failed ? cs.error : cs.onSurface;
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
                              // On and Off are the dot and the switch; the card's label says them.
                              DotName(
                                'VPN',
                                state: vpnWord(state),
                                on: on,
                                color: dot,
                                letters: DotLetters.capital,
                              ),
                              if (phase != VpnPhase.on && phase != VpnPhase.off)
                                Semantics(
                                  liveRegion: true,
                                  child: AnimatedSwitcher(
                                    duration: Motion.of(context, Motion.short4),
                                    child: Text(
                                      vpnWord(state),
                                      key: ValueKey(phase),
                                      style: text.bodyMedium?.copyWith(
                                        color: ink,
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
                            style: text.bodyMedium?.copyWith(color: cs.error),
                          ),
                          TextButton.icon(
                            style: TextButton.styleFrom(
                              padding: EdgeInsets.zero,
                            ),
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
            ],
          ),
        ),
      ),
    );
  }
}

/// Why nothing here opens in the browser, in the VPN card's words, with the button that turns the VPN on.
class VpnOffCard extends StatelessWidget {
  const VpnOffCard({super.key});

  @override
  Widget build(BuildContext context) {
    final vpn = AppScope.of(context).vpn;
    return ListenableBuilder(
      listenable: vpn,
      builder: (context, _) {
        final state = vpn.state;
        final busy =
            state.phase == VpnPhase.starting ||
            state.phase == VpnPhase.stopping;
        return ReasonCard(
          icon: Icons.vpn_lock_outlined,
          title: state.phase == VpnPhase.off
              ? 'The VPN is off'
              : vpnWord(state),
          fix: switch (state.phase) {
            VpnPhase.off => 'Turn it on to open machines in the browser.',
            VpnPhase.error => state.message,
            _ => null,
          },
          action: Align(
            alignment: Alignment.centerLeft,
            child: FilledButton(
              onPressed: busy ? null : () => toggleVpn(context),
              child: const Text('Turn on VPN'),
            ),
          ),
        );
      },
    );
  }
}
