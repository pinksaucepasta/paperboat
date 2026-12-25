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
    return _NamesNotice(
      title: 'Private DNS is set to $host',
      fix:
          'Machine names won’t open and Paperboat can be slow. In Android’s '
          'network settings, set Private DNS to Automatic or Off.',
      action: OutlinedButton(
        onPressed: () => _open(context),
        child: const Text('Open network settings'),
      ),
    );
  }
}

/// At the top of Home while the server the person chose uses a domain this phone does not take from it: machine names
/// under it would let that server stand in for somebody else's site.
class RefusedDomainNotice extends StatelessWidget {
  const RefusedDomainNotice({super.key, required this.domain});

  final String domain;

  @override
  Widget build(BuildContext context) => _NamesNotice(
    title: 'Names under $domain don’t open on this phone',
    fix:
        'It isn’t part of your server’s own domain. The server’s admin can use '
        'one under the server’s own domain instead.',
  );
}

class _NamesNotice extends StatelessWidget {
  const _NamesNotice({required this.title, required this.fix, this.action});

  final String title;
  final String fix;
  final Widget? action;

  @override
  Widget build(BuildContext context) => Semantics(
    liveRegion: true,
    container: true,
    child: Padding(
      padding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x2,
      ),
      child: ReasonCard(
        icon: Icons.dns_outlined,
        title: title,
        fix: fix,
        tone: ReasonTone.warning,
        action: action,
      ),
    ),
  );
}
