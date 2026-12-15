import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../theme/motion.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';
import '../widgets/tap_row.dart';
import 'ca_tutorial_screen.dart';
import 'vpn_card.dart';

/// The VPN tab: one big switch, what it does, and the addresses to use while it is on.
class VpnScreen extends StatelessWidget {
  const VpnScreen({super.key});

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return ListenableBuilder(
      listenable: Listenable.merge([models.vpn, models.machines]),
      builder: (context, _) {
        final state = models.vpn.state;
        final on = state.phase == VpnPhase.on;
        final withAddress = [
          for (final m in models.machines.machines)
            if (m.address != null) m,
        ];
        return FocusTraversalGroup(
          child: ListView(
            children: [
              const SizedBox(height: Space.x6),
              Center(
                child: _PowerButton(
                  state: state,
                  onTap: () => toggleVpn(context),
                ),
              ),
              const SizedBox(height: Space.x4),
              Center(
                child: Semantics(
                  liveRegion: true,
                  child: AnimatedSwitcher(
                    duration: Motion.of(context, Motion.short4),
                    child: Text(
                      vpnWord(state),
                      key: ValueKey(state.phase),
                      style: text.headlineSmall,
                    ),
                  ),
                ),
              ),
              if (state.message != null)
                Padding(
                  padding: const EdgeInsets.fromLTRB(
                    Space.x6,
                    Space.x2,
                    Space.x6,
                    0,
                  ),
                  child: Text(
                    state.message!,
                    textAlign: TextAlign.center,
                    style: text.bodyMedium?.copyWith(color: cs.error),
                  ),
                ),
              if (state.phase == VpnPhase.starting)
                Padding(
                  padding: const EdgeInsets.only(top: Space.x1),
                  child: Text(
                    'Tap to cancel',
                    textAlign: TextAlign.center,
                    style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
                  ),
                ),
              Padding(
                padding: const EdgeInsets.all(Space.x6),
                child: Text(
                  'The VPN lets this device reach your machines by name and address.',
                  textAlign: TextAlign.center,
                  style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
                ),
              ),
              if (on && state.privateDns != null)
                Padding(
                  padding: const EdgeInsets.fromLTRB(
                    Space.x4,
                    0,
                    Space.x4,
                    Space.x4,
                  ),
                  child: Text(
                    'Private DNS is set to ${state.privateDns}, so machine names won’t resolve. '
                    'Use addresses, or set Private DNS to Automatic in Android settings.',
                    style: text.bodyMedium?.copyWith(color: cs.warning),
                  ),
                ),
              if (on && state.address != null)
                CopyRow(label: 'VPN address', value: state.address!),
              if (on)
                for (final m in withAddress)
                  CopyRow(label: m.alias, value: m.dnsName ?? m.address!),
              const _BrowserHttps(),
              const Padding(
                padding: EdgeInsets.fromLTRB(Space.x4, Space.x4, Space.x4, 0),
                child: ReasonCard(
                  icon: Icons.info_outline,
                  title: 'If Chrome asks “Connect to nearby devices?”',
                  fix:
                      'Tap Continue, then Allow. Android asks once for all of Chrome. '
                      'If you said no: Settings > Apps > Chrome > Permissions > Nearby devices > Allow.',
                ),
              ),
              Padding(
                padding: const EdgeInsets.all(Space.x4),
                child: Text(
                  'Android allows one VPN at a time. Turning this on turns another VPN off.',
                  style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
                ),
              ),
            ],
          ),
        );
      },
    );
  }
}

/// The big round control. Looks and reads differently in every state, never by colour alone.
class _PowerButton extends StatelessWidget {
  const _PowerButton({required this.state, required this.onTap});

  final VpnState state;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final phase = state.phase;
    final on = phase == VpnPhase.on;
    final busy = phase == VpnPhase.starting || phase == VpnPhase.stopping;
    final fill = on
        ? cs.primary
        : phase == VpnPhase.error
        ? cs.errorContainer
        : cs.surfaceContainerHighest;
    final ink = on
        ? cs.onPrimary
        : phase == VpnPhase.error
        ? cs.onErrorContainer
        : cs.onSurfaceVariant;
    return Semantics(
      button: true,
      toggled: on,
      enabled: phase != VpnPhase.stopping,
      label: 'VPN, ${vpnWord(state)}',
      hint: on ? 'Double tap to turn off' : 'Double tap to turn on',
      excludeSemantics: true,
      onTap: phase == VpnPhase.stopping ? null : onTap,
      child: RepaintBoundary(
        child: InkResponse(
          key: const ValueKey('vpn-toggle'),
          onTap: phase == VpnPhase.stopping ? null : onTap,
          containedInkWell: true,
          customBorder: const CircleBorder(),
          child: AnimatedContainer(
            duration: Motion.of(context, Motion.short4),
            width: 144,
            height: 144,
            decoration: BoxDecoration(shape: BoxShape.circle, color: fill),
            child: Center(
              child: AnimatedSwitcher(
                duration: Motion.of(context, Motion.medium1),
                child: busy
                    ? SizedBox(
                        key: const ValueKey('busy'),
                        width: 40,
                        height: 40,
                        child: const CircularProgressIndicator(strokeWidth: 3),
                      )
                    : Icon(
                        Icons.power_settings_new,
                        key: ValueKey(phase),
                        size: 56,
                        color: ink,
                      ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

/// Browser HTTPS as a step, like `pb install` asks for it on a computer: until this device's certificate is installed,
/// a card says what it gives and opens the steps; then one row says it is set up. Everything else works without it.
class _BrowserHttps extends StatefulWidget {
  const _BrowserHttps();

  @override
  State<_BrowserHttps> createState() => _BrowserHttpsState();
}

class _BrowserHttpsState extends State<_BrowserHttps> {
  bool? _installed;

  @override
  void initState() {
    super.initState();
    _check();
  }

  Future<void> _check() async {
    final cert = AppScope.read(context).cert;
    await cert.refresh();
    if (mounted) setState(() => _installed = cert.installed);
  }

  Future<void> _open() async {
    await Navigator.of(
      context,
    ).push(MaterialPageRoute<void>(builder: (_) => const CaTutorialScreen()));
    _check();
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    if (_installed == true) {
      return TapRow(
        onTap: _open,
        child: Row(
          children: [
            Icon(Icons.check, size: 18, color: cs.success),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Text('Browser HTTPS is set up', style: text.titleMedium),
            ),
            Icon(Icons.chevron_right, size: 18, color: cs.onSurfaceVariant),
          ],
        ),
      );
    }
    return Padding(
      padding: const EdgeInsets.fromLTRB(Space.x4, Space.x4, Space.x4, 0),
      child: Card.filled(
        margin: EdgeInsets.zero,
        child: Padding(
          padding: const EdgeInsets.all(Space.x4),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Semantics(
                header: true,
                child: Text('Set up browser HTTPS', style: text.titleMedium),
              ),
              const SizedBox(height: Space.x2),
              Text(
                'Install this device’s certificate so machine names open in Chrome over https. '
                'Everything else works without it.',
                style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
              ),
              const SizedBox(height: Space.x4),
              FilledButton(onPressed: _open, child: const Text('Set up')),
            ],
          ),
        ),
      ),
    );
  }
}
