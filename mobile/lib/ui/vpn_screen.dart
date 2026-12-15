import 'package:material_ui/material_ui.dart';

import '../theme/icons.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../theme/motion.dart';
import '../theme/tokens.dart';
import '../widgets/copy.dart';
import '../widgets/tap_row.dart';
import 'ca_tutorial_screen.dart';

String vpnWord(VpnState s) => switch (s.phase) {
  VpnPhase.off => 'Off',
  VpnPhase.starting => 'Turning on',
  VpnPhase.on => 'On',
  VpnPhase.stopping => 'Turning off',
  VpnPhase.error => 'Couldn’t turn on',
};

/// The VPN tab: one big switch, what it does, and the addresses to use while it is on.
class VpnScreen extends StatelessWidget {
  const VpnScreen({super.key});

  Future<void> _toggle(BuildContext context) async {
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
            'Paperboat uses it to reach your machines.',
            style: Theme.of(sheet).textTheme.bodyMedium
                ?.copyWith(color: Tokens.of(sheet).mutedForeground),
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
    if (again == true && context.mounted) await _toggle(context);
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final t = Tokens.of(context);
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
                  onTap: () => _toggle(context),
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
                    style: text.bodyMedium?.copyWith(color: t.destructive),
                  ),
                ),
              if (state.phase == VpnPhase.starting)
                Padding(
                  padding: const EdgeInsets.only(top: Space.x1),
                  child: Text(
                    'Tap to cancel',
                    textAlign: TextAlign.center,
                    style: text.bodySmall?.copyWith(color: t.mutedForeground),
                  ),
                ),
              Padding(
                padding: const EdgeInsets.all(Space.x6),
                child: Text(
                  'The VPN lets this phone reach your machines by name and address.',
                  textAlign: TextAlign.center,
                  style: text.bodyMedium?.copyWith(color: t.mutedForeground),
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
                    style: text.bodyMedium?.copyWith(color: t.amber),
                  ),
                ),
              if (on && state.address != null)
                CopyRow(label: 'VPN address', value: state.address!),
              if (on)
                for (final m in withAddress)
                  CopyRow(label: m.alias, value: m.dnsName ?? m.address!),
              const _BrowserHttps(),
              Padding(
                padding: const EdgeInsets.all(Space.x4),
                child: Text(
                  'Android allows one VPN at a time. Turning this on turns another VPN off.',
                  style: text.bodySmall?.copyWith(color: t.mutedForeground),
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
class _PowerButton extends StatefulWidget {
  const _PowerButton({required this.state, required this.onTap});

  final VpnState state;
  final VoidCallback onTap;

  @override
  State<_PowerButton> createState() => _PowerButtonState();
}

class _PowerButtonState extends State<_PowerButton> {
  bool _focused = false;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final phase = widget.state.phase;
    final on = phase == VpnPhase.on;
    final busy = phase == VpnPhase.starting || phase == VpnPhase.stopping;
    final fill = on
        ? Tokens.brand
        : phase == VpnPhase.error
        ? t.destructive.withValues(alpha: 0.12)
        : t.surface;
    final ink = on
        ? t.primaryForeground
        : phase == VpnPhase.error
        ? t.destructive
        : t.mutedForeground;
    return Semantics(
      button: true,
      toggled: on,
      enabled: phase != VpnPhase.stopping,
      label: 'VPN, ${vpnWord(widget.state)}',
      hint: on ? 'Double tap to turn off' : 'Double tap to turn on',
      excludeSemantics: true,
      onTap: phase == VpnPhase.stopping ? null : widget.onTap,
      child: RepaintBoundary(
        child: InkResponse(
          key: const ValueKey('vpn-toggle'),
          onTap: phase == VpnPhase.stopping ? null : widget.onTap,
          onFocusChange: (f) => setState(() => _focused = f),
          containedInkWell: true,
          customBorder: const CircleBorder(),
          child: AnimatedContainer(
            duration: Motion.of(context, Motion.short4),
            width: 144,
            height: 144,
            decoration: BoxDecoration(
              shape: BoxShape.circle,
              color: fill,
              border: Border.all(
                color: _focused
                    ? t.brandInk
                    : busy
                    ? t.amber
                    : t.border,
                width: _focused || busy ? 3 : 1,
              ),
            ),
            child: Center(
              child: AnimatedSwitcher(
                duration: Motion.of(context, Motion.medium1),
                child: busy
                    ? SizedBox(
                        key: const ValueKey('busy'),
                        width: 40,
                        height: 40,
                        child: CircularProgressIndicator(
                          strokeWidth: 3,
                          color: t.amber,
                        ),
                      )
                    : Icon(
                        PhIcons.power,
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

/// Browser HTTPS as a step, like `pb install` asks for it on a computer: until this phone's certificate is installed,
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
    try {
      final info = await AppScope.read(context).core.caInfo();
      if (mounted) setState(() => _installed = info.installed);
    } catch (_) {
      if (mounted)
        setState(
          () => _installed = null,
        ); // the steps still open; they show their own error
    }
  }

  Future<void> _open() async {
    await Navigator.of(
      context,
    ).push(MaterialPageRoute<void>(builder: (_) => const CaTutorialScreen()));
    _check();
  }

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    if (_installed == true) {
      return TapRow(
        onTap: _open,
        child: Row(
          children: [
            Icon(PhIcons.check, size: 18, color: t.success),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Text('Browser HTTPS is set up', style: text.titleMedium),
            ),
            Icon(PhIcons.caretRight, size: 18, color: t.mutedForeground),
          ],
        ),
      );
    }
    return Padding(
      padding: const EdgeInsets.fromLTRB(Space.x4, Space.x4, Space.x4, 0),
      child: DecoratedBox(
        decoration: BoxDecoration(
          color: t.card,
          border: Border.all(color: t.border),
          borderRadius: BorderRadius.circular(Radii.lg),
        ),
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
                'Install this phone’s certificate so machine names open in Chrome over https. '
                'Everything else works without it.',
                style: text.bodyMedium?.copyWith(color: t.mutedForeground),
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
