import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/machines_model.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/states.dart';

const ssoFirst = 'Sign in with SSO on the web console first';

String _initial(String name) =>
    name.isEmpty ? '?' : String.fromCharCode(name.runes.first).toUpperCase();

const _personal = Workspace(id: 'personal', name: 'Personal');

/// The first thing in the drawer, as the console's top bar starts with its switcher: the workspace in use, and a tap
/// opens the list to switch.
class WorkspaceTile extends StatelessWidget {
  const WorkspaceTile({super.key});

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return ListenableBuilder(
      listenable: models.workspace,
      builder: (context, _) {
        final model = models.workspace;
        // Signed in always shows a switcher: Personal until the list says otherwise, an error with Retry if it fails.
        if (model.current == null && model.state == LoadState.failed) {
          return ListTile(
            title: const Text('Couldn’t load workspaces.'),
            subtitle: model.error == null ? null : Text(model.error!),
            trailing: TextButton(
              onPressed: () => unawaited(model.load()),
              child: const Text('Retry'),
            ),
            contentPadding: const EdgeInsets.symmetric(horizontal: Space.x4),
          );
        }
        final w = model.current ?? _personal;
        return ListTile(
          leading: CircleAvatar(radius: 14, child: Text(_initial(w.name))),
          title: Text(w.name, maxLines: 1, overflow: TextOverflow.ellipsis),
          subtitle: switch (w.kind) {
            'personal' => const Text('Personal'),
            'team' => const Text('Team'),
            _ => null,
          },
          trailing: const Icon(Icons.unfold_more),
          shape: const StadiumBorder(),
          contentPadding: const EdgeInsets.symmetric(horizontal: Space.x4),
          onTap: () => showModalBottomSheet<void>(
            context: context,
            isScrollControlled: true,
            useSafeArea: true,
            showDragHandle: true,
            builder: (_) => _WorkspaceSheet(models),
          ),
        );
      },
    );
  }
}

class _WorkspaceSheet extends StatefulWidget {
  const _WorkspaceSheet(this.models);

  final AppModels models;

  @override
  State<_WorkspaceSheet> createState() => _WorkspaceSheetState();
}

class _WorkspaceSheetState extends State<_WorkspaceSheet> {
  String _q = '';

  /// The id being switched to; the list waits while it is set.
  String? _busy;
  String? _error;
  bool _sso = false;

  @override
  void initState() {
    super.initState();
    unawaited(widget.models.workspace.load());
  }

  Future<void> _pick(Workspace w) async {
    final model = widget.models.workspace;
    if (w.id == model.current?.id) {
      Navigator.of(context).pop();
      return;
    }
    setState(() {
      _busy = w.id;
      _error = null;
      _sso = false;
    });
    try {
      // On success the app starts over at Home, which also closes this sheet.
      await model.switchTo(w.id);
    } catch (e) {
      if (!mounted) return;
      final forbidden = errorCode(e) == 'forbidden';
      setState(() {
        _busy = null;
        _sso = forbidden;
        _error = forbidden ? ssoFirst : errorText(e);
      });
    }
  }

  Future<void> _console() async {
    final core = widget.models.core;
    try {
      await core.openBrowser(await core.consoleUrl());
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  Widget _errorRow(TextStyle? body, ColorScheme cs) => Padding(
    padding: const EdgeInsets.symmetric(
      horizontal: Space.x4,
      vertical: Space.x2,
    ),
    child: Semantics(
      liveRegion: true,
      child: Row(
        children: [
          Expanded(
            child: Text(_error!, style: body?.copyWith(color: cs.error)),
          ),
          if (_sso)
            TextButton(onPressed: _console, child: const Text('Open console')),
        ],
      ),
    ),
  );

  Widget _list(List<Workspace> shown, TextStyle? body, ColorScheme cs) {
    final model = widget.models.workspace;
    if (model.items.isEmpty) return const SizedBox(height: Space.x6);
    if (shown.isEmpty) {
      return Padding(
        padding: const EdgeInsets.all(Space.x6),
        child: Text(
          'No workspace matches “$_q”',
          textAlign: TextAlign.center,
          style: body?.copyWith(color: cs.onSurfaceVariant),
        ),
      );
    }
    final current = model.current?.id;
    return ListView.builder(
      // A few rows hug the sheet; hundreds fill it and build only the rows in view (a shrink-wrapped list builds all).
      shrinkWrap: shown.length <= 12,
      itemCount: shown.length,
      itemBuilder: (context, i) {
        final w = shown[i];
        final detail = w.detail;
        return ListTile(
          enabled: _busy == null,
          selected: w.id == current,
          leading: CircleAvatar(radius: 14, child: Text(_initial(w.name))),
          title: Text(w.name, maxLines: 1, overflow: TextOverflow.ellipsis),
          subtitle: detail.isEmpty ? null : Text(detail),
          trailing: w.id == current ? const Icon(Icons.check) : null,
          contentPadding: const EdgeInsets.symmetric(horizontal: Space.x4),
          onTap: () => _pick(w),
        );
      },
    );
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final model = widget.models.workspace;
    return Padding(
      padding: EdgeInsets.only(bottom: MediaQuery.viewInsetsOf(context).bottom),
      child: ListenableBuilder(
        listenable: model,
        builder: (context, _) {
          final needle = _q.trim().toLowerCase();
          final shown = [
            for (final w in model.items)
              if (w.name.toLowerCase().contains(needle)) w,
          ];
          final loading =
              model.state == LoadState.loading && model.items.isEmpty;
          return Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(
                  Space.x4,
                  0,
                  Space.x4,
                  Space.x2,
                ),
                child: Text('Workspaces', style: text.titleMedium),
              ),
              Padding(
                padding: const EdgeInsets.symmetric(horizontal: Space.x4),
                child: SearchBar(
                  hintText: 'Search workspaces',
                  elevation: const WidgetStatePropertyAll(0),
                  leading: const Icon(Icons.search),
                  onChanged: (v) => setState(() => _q = v),
                ),
              ),
              if (_busy != null || loading)
                const Padding(
                  padding: EdgeInsets.only(top: Space.x2),
                  child: LinearProgressIndicator(),
                ),
              if (_error != null) _errorRow(text.bodyMedium, cs),
              if (model.state == LoadState.failed && model.items.isEmpty)
                LoadError(
                  what: 'workspaces',
                  message: model.error,
                  onRetry: () => unawaited(model.load()),
                )
              else
                Flexible(child: _list(shown, text.bodyMedium, cs)),
            ],
          );
        },
      ),
    );
  }
}
