import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';
import '../widgets/sheets.dart';
import '../widgets/tap_row.dart';
import 'ca_tutorial_screen.dart';
import 'format.dart';
import 'new_service.dart';
import 'vpn_card.dart';

/// "Open in browser": one row per published port, each opening a full URL (https once this device's certificate
/// is installed, otherwise http). Needs the VPN; says so, and turns it on from here.
Future<void> showBrowserSheet(BuildContext context, Machine machine) =>
    showSheet<void>(
      context,
      builder: (sheet) => _BrowserSheet(machineId: machine.id, outer: context),
    );

class _BrowserSheet extends StatelessWidget {
  const _BrowserSheet({required this.machineId, required this.outer});

  final String machineId;

  /// The screen that opened the sheet; the certificate steps open on it.
  final BuildContext outer;

  Future<void> _open(
    BuildContext context,
    MachineService service,
    bool? installed,
  ) async {
    final models = AppScope.of(context);
    final url = browserUrl(service.host, certInstalled: installed);
    Navigator.of(context).pop();
    try {
      await models.core.openBrowser(url);
    } catch (e) {
      if (outer.mounted) showMessage(outer, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final text = Theme.of(context).textTheme;
    return ListenableBuilder(
      listenable: Listenable.merge([models.vpn, models.cert, models.machines]),
      builder: (context, _) {
        final machine = models.machines.byId(machineId);
        if (machine == null) {
          return const Padding(
            padding: EdgeInsets.all(Space.x6),
            child: Text('This machine is no longer listed.'),
          );
        }
        final vpnOn = models.vpn.state.phase == VpnPhase.on;
        final installed = models.cert.installed;
        final forced = [
          for (final s in machine.services)
            if (forcedHttps(s.host)) s,
        ];
        return SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(
                  Space.x4,
                  0,
                  Space.x4,
                  Space.x3,
                ),
                child: Semantics(
                  header: true,
                  child: Text(
                    'Open ${machine.alias} in the browser',
                    style: text.titleMedium,
                  ),
                ),
              ),
              if (!vpnOn)
                Padding(
                  padding: const EdgeInsets.fromLTRB(
                    Space.x4,
                    0,
                    Space.x4,
                    Space.x3,
                  ),
                  child: ReasonCard(
                    icon: Icons.vpn_lock_outlined,
                    title: 'The VPN is off',
                    fix: 'Turn it on to open machines in the browser.',
                    action: Align(
                      alignment: Alignment.centerLeft,
                      child: FilledButton(
                        onPressed: models.vpn.state.phase == VpnPhase.stopping
                            ? null
                            : () => toggleVpn(context),
                        child: const Text('Turn on VPN'),
                      ),
                    ),
                  ),
                ),
              if (machine.services.isEmpty)
                Padding(
                  padding: const EdgeInsets.fromLTRB(
                    Space.x4,
                    0,
                    Space.x4,
                    Space.x4,
                  ),
                  child: ReasonCard(
                    icon: Icons.public,
                    title: '${machine.alias} has no published ports',
                    fix: machine.canManage
                        ? 'Publish a port to open it here.'
                        : 'Only someone who manages ${machine.alias} can publish one.',
                    action: machine.canManage
                        ? Align(
                            alignment: Alignment.centerLeft,
                            child: OutlinedButton(
                              onPressed: () {
                                Navigator.of(context).pop();
                                showNewService(outer, machine);
                              },
                              child: const Text('New service'),
                            ),
                          )
                        : null,
                  ),
                )
              else
                for (final s in machine.services)
                  _ServiceRow(
                    service: s,
                    enabled: vpnOn,
                    url: browserUrl(s.host, certInstalled: installed),
                    onTap: () => _open(context, s, installed),
                  ),
              // With the VPN off nothing opens, so the scheme and the Chrome notes would only be noise.
              if (machine.services.isNotEmpty && vpnOn)
                Padding(
                  padding: const EdgeInsets.fromLTRB(
                    Space.x4,
                    Space.x3,
                    Space.x4,
                    Space.x4,
                  ),
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      _Https(
                        installed: installed,
                        forced: forced.isNotEmpty,
                        onSetUp: () {
                          Navigator.of(context).pop();
                          Navigator.of(outer).push(
                            MaterialPageRoute<void>(
                              builder: (_) => const CaTutorialScreen(),
                            ),
                          );
                        },
                      ),
                      const SizedBox(height: Space.x3),
                      Text(
                        'If Chrome asks “Connect to nearby devices?”, tap Continue, then Allow. '
                        'If you said no: Settings > Apps > Chrome > Permissions > Nearby devices > Allow.',
                        style: text.bodySmall?.copyWith(
                          color: Theme.of(context).colorScheme.onSurfaceVariant,
                        ),
                      ),
                    ],
                  ),
                ),
              Padding(
                padding: EdgeInsets.only(
                  bottom: MediaQuery.viewPaddingOf(context).bottom,
                ),
              ),
            ],
          ),
        );
      },
    );
  }
}

class _ServiceRow extends StatelessWidget {
  const _ServiceRow({
    required this.service,
    required this.enabled,
    required this.url,
    required this.onTap,
  });

  final MachineService service;
  final bool enabled;
  final String url;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final ink = enabled ? cs.onSurface : cs.onSurfaceVariant;
    return Opacity(
      opacity: enabled ? 1 : 0.6,
      child: TapRow(
        onTap: enabled ? onTap : null,
        trailing: IconButton(
          tooltip: 'Copy the address of port ${service.port}',
          onPressed: () => copyText(context, url, 'address'),
          icon: const Icon(Icons.content_copy, size: 20),
        ),
        child: Row(
          children: [
            Container(
              constraints: const BoxConstraints(minWidth: 56),
              padding: const EdgeInsets.symmetric(vertical: Space.x1),
              decoration: BoxDecoration(
                color: cs.secondaryContainer,
                borderRadius: BorderRadius.circular(8),
              ),
              alignment: Alignment.center,
              child: Text('${service.port}', style: AppText.mono(size: 13)),
            ),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    service.host,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: AppText.mono(size: 13).copyWith(color: ink),
                  ),
                  for (final n in service.names)
                    Text(
                      n,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: text.bodyMedium?.copyWith(
                        color: cs.onSurfaceVariant,
                      ),
                    ),
                ],
              ),
            ),
            Icon(Icons.open_in_new, size: 20, color: cs.onSurfaceVariant),
          ],
        ),
      ),
    );
  }
}

/// Which scheme the rows use, and the way to https.
class _Https extends StatelessWidget {
  const _Https({
    required this.installed,
    required this.forced,
    required this.onSetUp,
  });

  final bool? installed;
  final bool forced;
  final VoidCallback onSetUp;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final muted = text.bodySmall?.copyWith(color: cs.onSurfaceVariant);
    if (installed == true) {
      return Row(
        children: [
          Icon(Icons.lock_outline, size: 18, color: cs.success),
          const SizedBox(width: Space.x2),
          Expanded(child: Text('Opens over https', style: muted)),
        ],
      );
    }
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text(
          forced
              ? 'Opens over http. Chrome sends .dev and .app names to https, '
                    'which needs this phone’s certificate.'
              : 'Opens over http. Install this phone’s certificate for https.',
          style: muted,
        ),
        const SizedBox(height: Space.x2),
        OutlinedButton(onPressed: onSetUp, child: const Text('Set up HTTPS')),
      ],
    );
  }
}
