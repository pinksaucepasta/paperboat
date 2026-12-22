import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';

enum _Step { idle, sending, sent, failed }

/// Report a problem: sends the redacted diagnostic bundle `pb bugreport` sends, and shows the support reference to
/// quote. The references offer a log to share (WireGuard LogViewerActivity.kt:114-149, Mullvad ViewLogsScreen.kt:83-109,
/// NetBird TroubleshootFragment.java:236-325, Pangolin LogsActivity.kt:101-160, Tailscale BugReportView.kt:63); here
/// support receives it, so nothing is left on the device to hand around.
class ReportProblemScreen extends StatefulWidget {
  const ReportProblemScreen({super.key});

  @override
  State<ReportProblemScreen> createState() => _ReportProblemScreenState();
}

class _ReportProblemScreenState extends State<ReportProblemScreen> {
  _Step _step = _Step.idle;
  String _reference = '';
  String _error = '';

  Future<void> _send() async {
    final models = AppScope.read(context);
    setState(() => _step = _Step.sending);
    try {
      final reference = await models.core.sendReport();
      models.haptics.medium();
      if (mounted) {
        setState(() {
          _reference = reference;
          _step = _Step.sent;
        });
      }
    } catch (e) {
      if (mounted) {
        setState(() {
          _error = errorText(e);
          _step = _Step.failed;
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Scaffold(
      appBar: AppBar(title: const Text('Report a problem')),
      body: FocusTraversalGroup(
        child: ListView(
          padding: const EdgeInsets.fromLTRB(
            Space.x4,
            Space.x4,
            Space.x4,
            0,
          ).add(Space.screen(context)),
          children: [
            if (_step == _Step.sent) ...[
              const ReasonCard(
                icon: Icons.check_circle_outline,
                title: 'Report sent',
                fix: 'Give support this reference so they can find it.',
                tone: ReasonTone.success,
              ),
              const SizedBox(height: Space.x2),
              Card.filled(
                margin: EdgeInsets.zero,
                clipBehavior: Clip.antiAlias,
                child: CopyRow(label: 'Support reference', value: _reference),
              ),
              const SizedBox(height: Space.x4),
              FilledButton(
                onPressed: () => Navigator.of(context).maybePop(),
                child: const Text('Done'),
              ),
            ] else ...[
              Text(
                'Something not working? Send support what Paperboat recorded on this device.',
                style: text.bodyLarge,
              ),
              const SizedBox(height: Space.x3),
              Text(
                'The report holds the recent errors this app hit (their kind and where they happened), the app version and whether the VPN is on. It never holds your files, terminal text or passwords.',
                style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
              ),
              const SizedBox(height: Space.x4),
              if (_step == _Step.failed)
                ProblemCard(
                  title: 'The report was not sent',
                  message: _error,
                  onRetry: _send,
                  retryLabel: 'Try again',
                )
              else
                FilledButton(
                  onPressed: _step == _Step.sending ? null : _send,
                  child: Text(
                    _step == _Step.sending ? 'Sending…' : 'Send report',
                  ),
                ),
            ],
          ],
        ),
      ),
    );
  }
}
