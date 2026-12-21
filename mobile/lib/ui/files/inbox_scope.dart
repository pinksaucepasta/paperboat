import 'package:material_ui/material_ui.dart';

import '../../state/app_models.dart';
import '../../theme/space.dart';
import '../../widgets/sheets.dart';
import '../../widgets/tap_row.dart';
import '../format.dart';
import '../machine_row.dart';
import 'choose_machine_sheet.dart';
import 'machine_order.dart';

/// "Inbox of: This device ▾": whose Inbox the page shows. A sheet picks it, so a long machine list stays searchable.
class ScopeButton extends StatelessWidget {
  const ScopeButton({super.key});

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final scope = models.files.scope;
    final name = scope == null
        ? 'This device'
        : models.machines.byId(scope)?.alias ?? 'a machine';
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: Space.x4),
      child: Align(
        alignment: Alignment.centerLeft,
        child: OutlinedButton.icon(
          onPressed: () => _choose(context),
          icon: const Icon(Icons.expand_more),
          iconAlignment: IconAlignment.end,
          label: Text('Inbox of $name', overflow: TextOverflow.ellipsis),
        ),
      ),
    );
  }

  Future<void> _choose(BuildContext context) async {
    final models = AppScope.of(context);
    await showListSheet<void>(
      context,
      title: 'Show the Inbox of',
      builder: (sheet, controller) => _ScopeSheet(
        controller: controller,
        onChosen: (id) {
          Navigator.of(sheet).pop();
          models.files.chooseScope(id);
        },
      ),
    );
  }
}

class _ScopeSheet extends StatefulWidget {
  const _ScopeSheet({required this.controller, required this.onChosen});

  final ScrollController controller;
  final void Function(String? machineId) onChosen;

  @override
  State<_ScopeSheet> createState() => _ScopeSheetState();
}

class _ScopeSheetState extends State<_ScopeSheet> {
  String _q = '';
  final _order = MachineOrder();

  @override
  Widget build(BuildContext context) {
    // The list follows the machines (it may still be loading), in the order it was first shown.
    return ListenableBuilder(
      listenable: AppScope.of(context).machines,
      builder: _build,
    );
  }

  Widget _build(BuildContext context, Widget? _) {
    final models = AppScope.of(context);
    final text = Theme.of(context).textTheme;
    final cs = Theme.of(context).colorScheme;
    final all = models.machines.machines;
    final needle = _q.toLowerCase();
    final shown = _order
        .of(all)
        .where((m) => m.alias.toLowerCase().contains(needle))
        .toList();
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (all.length > 6)
          Padding(
            padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x2),
            child: SearchBar(
              hintText: 'Search machines',
              elevation: const WidgetStatePropertyAll(0),
              leading: const Icon(Icons.search),
              onChanged: (v) => setState(() => _q = v.trim()),
            ),
          ),
        Expanded(
          child: ListView(
            controller: widget.controller,
            children: [
              if (needle.isEmpty)
                TapRow(
                  minHeight: 56,
                  onTap: () => widget.onChosen(null),
                  child: Row(
                    children: [
                      Expanded(
                        child: Text('This device', style: text.titleMedium),
                      ),
                      if (models.files.scope == null) const Icon(Icons.check),
                    ],
                  ),
                ),
              for (final m in shown)
                TapRow(
                  minHeight: 56,
                  onTap: m.filesReady ? () => widget.onChosen(m.id) : null,
                  child: Row(
                    children: [
                      Icon(
                        platformIcon(m.platform),
                        color: cs.onSurfaceVariant,
                      ),
                      const SizedBox(width: Space.x3),
                      Expanded(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            MachineName(m),
                            if (!m.filesReady)
                              Text(
                                filesReason(
                                  m,
                                  AppScope.of(context).workspace.current,
                                ),
                                style: text.bodySmall?.copyWith(
                                  color: cs.onSurface,
                                ),
                              ),
                          ],
                        ),
                      ),
                      if (models.files.scope == m.id) const Icon(Icons.check),
                    ],
                  ),
                ),
            ],
          ),
        ),
        const SizedBox(height: Space.x4),
      ],
    );
  }
}
