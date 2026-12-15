import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/machines_model.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/section_header.dart';
import '../widgets/skeleton.dart';
import '../widgets/status_dot.dart';
import '../widgets/tap_row.dart';

String _bare(String url) => url.replaceFirst(RegExp('^https?://'), '');

String _stateWord(String state) => state.isEmpty
    ? ''
    : state[0].toUpperCase() + state.substring(1).replaceAll('_', ' ');

bool _live(String state) =>
    const {'active', 'online', 'connected', 'running', 'up'}.contains(state);

/// The machine's active previews and tunnels, each opening its https address in the browser. Read only: they
/// are started and stopped from a computer or the console. Each list has its own empty and error state.
class MachineLinksSections extends StatefulWidget {
  const MachineLinksSections({super.key, required this.machineId});

  final String machineId;

  @override
  State<MachineLinksSections> createState() => _MachineLinksSectionsState();
}

class _MachineLinksSectionsState extends State<MachineLinksSections> {
  LoadState _state = LoadState.loading;
  MachineLinks _links = const MachineLinks();
  String? _error;

  @override
  void initState() {
    super.initState();
    _fetch();
  }

  void _reload() {
    setState(() => _state = LoadState.loading);
    _fetch();
  }

  Future<void> _fetch() async {
    try {
      final links = await AppScope.read(context).core
          .machineLinks(widget.machineId);
      if (!mounted) return;
      setState(() {
        _links = links;
        _state = LoadState.ready;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _error = errorText(e);
        _state = LoadState.failed;
      });
    }
  }

  Future<void> _open(String url) async {
    try {
      await AppScope.of(context).core.openBrowser(url);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final previews = _links.previews;
    final tunnels = _links.tunnels;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        const SectionHeader('Previews'),
        ..._list(
          empty: 'No previews are running on this machine.',
          items: [
            for (final p in previews)
              _LinkRow(
                title: _bare(p.url),
                subtitle: p.target,
                state: p.state,
                label: 'Open preview ${_bare(p.url)}',
                onTap: () => _open(p.url),
              ),
          ],
        ),
        const SectionHeader('Tunnels'),
        ..._list(
          empty: 'This machine has no tunnels.',
          items: [
            for (final tn in tunnels)
              _LinkRow(
                title: tn.name.isEmpty ? _bare(tn.url) : tn.name,
                subtitle: tn.name.isEmpty ? '' : _bare(tn.url),
                state: tn.state,
                label:
                    'Open tunnel ${tn.name.isEmpty ? _bare(tn.url) : tn.name}',
                onTap: () => _open(tn.url),
              ),
          ],
        ),
        Padding(
          padding: const EdgeInsets.fromLTRB(Space.x4, Space.x3, Space.x4, 0),
          child: Text(
            'Start or stop previews and tunnels from a computer or the console.',
            style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
          ),
        ),
      ],
    );
  }

  List<Widget> _list({required String empty, required List<Widget> items}) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    switch (_state) {
      case LoadState.loading:
        return const [
          Padding(
            padding: EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
            child: Skeleton(height: 16),
          ),
        ];
      case LoadState.failed:
        return [
          Padding(
            padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  _error ?? 'Couldn’t load this list.',
                  style: text.bodyMedium?.copyWith(color: cs.error),
                ),
                const SizedBox(height: Space.x2),
                OutlinedButton(onPressed: _reload, child: const Text('Retry')),
              ],
            ),
          ),
        ];
      case LoadState.ready:
        if (items.isEmpty) {
          return [
            Padding(
              padding: const EdgeInsets.fromLTRB(
                Space.x4,
                Space.x2,
                Space.x4,
                0,
              ),
              child: Text(
                empty,
                style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
              ),
            ),
          ];
        }
        return items;
    }
  }
}

class _LinkRow extends StatelessWidget {
  const _LinkRow({
    required this.title,
    required this.subtitle,
    required this.state,
    required this.label,
    required this.onTap,
  });

  final String title;
  final String subtitle;
  final String state;
  final String label;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final muted = text.bodySmall?.copyWith(color: cs.onSurfaceVariant);
    return Semantics(
      hint: label,
      child: TapRow(
        onTap: onTap,
        child: Row(
          children: [
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    title,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: AppText.mono().copyWith(color: cs.onSurface),
                  ),
                  if (subtitle.isNotEmpty)
                    Text(
                      subtitle,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: muted,
                    ),
                  if (state.isNotEmpty)
                    Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        StatusDot(on: _live(state)),
                        const SizedBox(width: 6),
                        Text(_stateWord(state), style: muted),
                      ],
                    ),
                ],
              ),
            ),
            const SizedBox(width: Space.x2),
            Icon(Icons.open_in_new, size: 20, color: cs.onSurfaceVariant),
          ],
        ),
      ),
    );
  }
}
