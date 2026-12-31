import 'dart:async';
import 'dart:math';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/list_refresh.dart';
import '../theme/motion.dart';
import '../theme/space.dart';
import '../widgets/section_header.dart';
import '../widgets/shown.dart';
import '../widgets/status_dot.dart';
import 'lists.dart';
import 'machine_actions.dart';
import 'paged_list.dart';

/// How many cards the strip shows; See all has the rest.
const _most = 10;

/// The Terminals page's own first page (paged_list.dart).
const _key = 'terminals:|open|';

/// The terminals that are running, those somebody is in first (the server's order), as a row of cards at the top of
/// Home: one tap is back in a session, from a cold start too. It shows the first page of the Terminals list, and nothing
/// at all while there are none (or they cannot be read: that page says why).
class OpenTerminals extends StatefulWidget {
  const OpenTerminals({super.key, required this.onAll});

  final VoidCallback onAll;

  @override
  State<OpenTerminals> createState() => _OpenTerminalsState();
}

class _OpenTerminalsState extends State<OpenTerminals> with Shown {
  late final AppModels _models = AppScope.read(context);
  late final ListRefresh _lists;
  Paged<TerminalRow>? _page;

  @override
  void initState() {
    super.initState();
    _lists = _models.lists..addListener(_moved);
    _page = _models.pages.read<TerminalRow>(_key);
    unawaited(_load(kept: _page == null));
  }

  @override
  void dispose() {
    _lists.removeListener(_moved);
    super.dispose();
  }

  void _moved() {
    if (!_lists.covers('terminals')) return;
    if (shown) {
      unawaited(_load());
    } else {
      _behind = true;
      _old = _models.pages.read(_key);
    }
  }

  /// The list moved while Home was not on screen.
  var _behind = false;

  /// The page kept when it did: a newer one is the Terminals page's own read, which will do for the strip too.
  Paged<TerminalRow>? _old;

  @override
  void onShown() {
    if (!_behind) return;
    final seen = _models.pages.read<TerminalRow>(_key);
    if (seen != null && !identical(seen, _old)) {
      _behind = false;
      _page = seen;
    } else {
      unawaited(_load());
    }
  }

  Future<void> _load({bool kept = false}) async {
    _behind = false;
    final scope = _models.pages.scope;
    // False for a reply that crossed a workspace switch.
    bool show(Paged<TerminalRow>? page) {
      final shown = _models.workspace.current?.id;
      if (page == null || !mounted || scope != _models.pages.scope) {
        return false;
      }
      if (shown != null && page.workspace != null && page.workspace != shown) {
        return false;
      }
      setState(() => _page = page);
      return true;
    }

    try {
      if (kept) show(await _models.core.keptTerminals());
      final page = await _models.core.terminalsList();
      // The Terminals page opens on it.
      if (!show(page)) return;
      _models.pages.write(_key, page, scope: scope);
      final said = Paged(
        await _models.core.describeTerminals(page.items),
        page.total,
        page.next,
        workspace: page.workspace,
      );
      if (identical(_page, page) && show(said)) {
        _models.pages.write(_key, said, scope: scope);
      }
    } catch (_) {
      // What showed stays; the Terminals page says what is wrong.
    }
  }

  @override
  Widget build(BuildContext context) {
    return ListenableBuilder(
      listenable: _models.machines,
      builder: (context, _) {
        final open = [
          for (final t in _page?.items ?? const <TerminalRow>[])
            if (!t.shared)
              if (_models.machines.byId(t.machineId) case final Machine m
                  when m.terminalReady)
                (t, m),
        ];
        return MotionSize(
          alignment: Alignment.topCenter,
          child: open.isEmpty
              ? const SizedBox(width: double.infinity)
              : _strip(context, open),
        );
      },
    );
  }

  Widget _strip(BuildContext context, List<(TerminalRow, Machine)> open) =>
      Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          SectionHeader(
            'Open terminals',
            trailing: TextButton(
              onPressed: widget.onAll,
              child: const Text('See all'),
            ),
          ),
          SingleChildScrollView(
            scrollDirection: Axis.horizontal,
            padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x3),
            child: IntrinsicHeight(
              child: Row(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  for (final (t, m) in open.take(_most))
                    Padding(
                      padding: const EdgeInsets.only(right: Space.x2),
                      child: _Card(terminal: t, machine: m),
                    ),
                ],
              ),
            ),
          ),
        ],
      );
}

class _Card extends StatelessWidget {
  const _Card({required this.terminal, required this.machine});

  final TerminalRow terminal;
  final Machine machine;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final (state, tone) = terminalState(
      terminal.state,
      machine,
      terminal.status,
    );
    return Semantics(
      button: true,
      child: Card.outlined(
        margin: EdgeInsets.zero,
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          onTap: () => openTerminal(
            context,
            machine,
            sessionId: terminal.id,
            name: terminal.name,
            named: terminal.named,
          ),
          child: Container(
            width: min(200, MediaQuery.sizeOf(context).width * 0.6),
            constraints: const BoxConstraints(minHeight: 64),
            padding: const EdgeInsets.all(Space.x3),
            child: Column(
              mainAxisAlignment: MainAxisAlignment.center,
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                DotName(
                  terminal.label,
                  state: state,
                  on: tone == Tone.good,
                  color: tone.color(cs),
                  style: text.titleSmall,
                ),
                Text(
                  [
                    if (terminal.status case final status?) status.state.word,
                    machine.alias,
                    ?terminal.activity,
                  ].join(' · '),
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}
