import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../widgets/section_header.dart';
import 'remote_inbox.dart';
import 'team_rows.dart';

/// The console's Files tab on a machine's page: what waits for this machine to approve, then its Inbox.
class MachineFiles extends StatelessWidget {
  const MachineFiles({super.key, required this.machine});

  final Machine machine;

  @override
  Widget build(BuildContext context) {
    final files = AppScope.of(context).files;
    return ListenableBuilder(
      listenable: files,
      builder: (context, _) {
        final waiting = [
          for (final r in files.requests)
            if (r.destinationId == machine.id) r,
        ];
        return ListView(
          children: [
            if (waiting.isNotEmpty) ...[
              const SectionHeader('Waiting for you'),
              for (final r in waiting)
                RequestRow(key: ValueKey(r.id), request: r),
            ],
            RemoteInboxSection(machineId: machine.id),
          ],
        );
      },
    );
  }
}
