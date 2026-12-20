import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';

/// Across the top of the app while Android's Private DNS is set to a host (strict mode). Android then sends every
/// lookup of every app to that host over TLS, Paperboat's own included: when the host is slow, blocks our names or the
/// network blocks its port, the app loads slowly or fails, and the VPN's machine names cannot resolve at all. The
/// person fixes it in Android's settings, so the notice says where. Tailscale does not detect this; it is the one
/// setting we have seen make the app fail with nothing else wrong.
class PrivateDnsNotice extends StatelessWidget {
  const PrivateDnsNotice({super.key, required this.host});

  final String host;

  Future<void> _open(BuildContext context) async {
    try {
      await AppScope.of(context).core
          .openSystemSettings(SystemSettingsPage.network);
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Semantics(
      liveRegion: true,
      container: true,
      child: Container(
        width: double.infinity,
        color: cs.tertiaryContainer,
        padding: const EdgeInsets.symmetric(
          horizontal: Space.x4,
          vertical: Space.x2,
        ),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Padding(
              padding: const EdgeInsets.only(top: 2),
              child: Icon(
                Icons.dns_outlined,
                size: 18,
                color: cs.onTertiaryContainer,
              ),
            ),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    'Private DNS is set to $host. Android sends every lookup, '
                    'Paperboat’s too, to that server, so the app can load '
                    'slowly or fail and machine names won’t resolve. Set '
                    'Private DNS to Automatic or Off (Settings, Network & '
                    'internet, Private DNS).',
                    style: text.bodySmall?.copyWith(
                      color: cs.onTertiaryContainer,
                    ),
                  ),
                  TextButton(
                    onPressed: () => _open(context),
                    style: TextButton.styleFrom(
                      foregroundColor: cs.onTertiaryContainer,
                      padding: EdgeInsets.zero,
                      minimumSize: const Size(48, 36),
                      alignment: Alignment.centerLeft,
                    ),
                    child: const Text('Open network settings'),
                  ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}
