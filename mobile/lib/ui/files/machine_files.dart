import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../theme/space.dart';
import '../../widgets/section_header.dart';
import '../../widgets/shown.dart';
import 'remote_inbox.dart';
import 'team_rows.dart';
import 'transfer_row.dart';

/// The console's Files tab on a machine's page: what waits for this machine to approve, the transfers to and from it,
/// then its Inbox.
class MachineFiles extends StatelessWidget {
  const MachineFiles({super.key, required this.machine});

  final Machine machine;

  @override
  Widget build(BuildContext context) {
    final files = AppScope.of(context).files;
    final inbox = files.remoteFor(machine.id);
    return PollWhileShown(
      onTick: inbox.load,
      child: ListenableBuilder(
        listenable: files,
        builder: (context, _) {
          final waiting = [
            for (final r in files.requests)
              if (r.destinationId == machine.id) r,
          ];
          final configWaiting = [
            for (final r in files.configRequests)
              if (r.machineId == machine.id) r,
          ];
          final transfers = [
            for (final t in files.transfers)
              if (t.machineId == machine.id) t,
          ];
          return RefreshIndicator(
            onRefresh: () => Future.wait([files.loadShared(), inbox.load()]),
            child: CustomScrollView(
              physics: const AlwaysScrollableScrollPhysics(),
              slivers: [
                SliverList.list(
                  children: [
                    if (waiting.isNotEmpty || configWaiting.isNotEmpty) ...[
                      const SectionHeader('Waiting for you'),
                      for (final r in waiting)
                        RequestRow(key: ValueKey(r.id), request: r),
                      for (final r in configWaiting)
                        ConfigRequestRow(
                          key: ValueKey(
                            'config:${r.machineId}:${r.repositoryId}',
                          ),
                          request: r,
                        ),
                    ],
                    if (transfers.isNotEmpty) ...[
                      TransfersHeader(files: files),
                      for (final t in transfers)
                        TransferRow(
                          transfer: t,
                          deviceName: machine.alias,
                          download: files.isDownload(t.id),
                        ),
                    ],
                    const SectionHeader('Inbox'),
                  ],
                ),
                ListingSection(machineId: machine.id),
                SliverPadding(padding: Space.list(context)),
              ],
            ),
          );
        },
      ),
    );
  }
}
