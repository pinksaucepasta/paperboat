import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';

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
    return Semantics(
      liveRegion: true,
      container: true,
      child: Padding(
        padding: const EdgeInsets.symmetric(
          horizontal: Space.x4,
          vertical: Space.x2,
        ),
        child: ReasonCard(
          icon: Icons.dns_outlined,
          title: 'Private DNS is set to $host',
          fix:
              'Android sends every lookup, Paperboat’s too, to that server, '
              'so the app can load slowly or fail and machine names won’t '
              'resolve. Set Private DNS to Automatic or Off (Settings, '
              'Network & internet, Private DNS).',
          tone: ReasonTone.warning,
          action: Align(
            alignment: Alignment.centerLeft,
            child: TextButton(
              onPressed: () => _open(context),
              style: TextButton.styleFrom(
                padding:
                    EdgeInsets.zero, // its label lines up with the text above
                foregroundColor: Theme.of(context)
                    .colorScheme
                    .onTertiaryContainer,
              ),
              child: const Text('Open network settings'),
            ),
          ),
        ),
      ),
    );
  }
}
