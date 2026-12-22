import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';

/// At the top of Home while Android's Private DNS is set to a host (strict mode). Android then sends every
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
    final ink = Theme.of(context).colorScheme.onTertiaryContainer;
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
              'Machine names won’t open and Paperboat can be slow. In Android’s '
              'network settings, set Private DNS to Automatic or Off.',
          tone: ReasonTone.warning,
          action: OutlinedButton(
            onPressed: () => _open(context),
            style: OutlinedButton.styleFrom(
              foregroundColor: ink,
              side: BorderSide(color: ink),
            ),
            child: const Text('Open network settings'),
          ),
        ),
      ),
    );
  }
}
