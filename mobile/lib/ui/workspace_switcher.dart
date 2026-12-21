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

/// The line under an account's name: its email when the name is another, and the server when it is not the build's.
String? _accountDetail(SavedAccount a) {
  final server = a.customServer ? Uri.tryParse(a.serverUrl)?.host ?? '' : '';
  final detail = [
    if (a.displayName.isNotEmpty) a.email,
    if (server.isNotEmpty) server,
  ].join(' · ');
  return detail.isEmpty ? null : detail;
}

/// One saved account as a row; [onTap] null leaves it as the current one.
class _AccountRow extends StatelessWidget {
  const _AccountRow(this.account, {this.onTap, this.enabled = true});

  final SavedAccount account;
  final VoidCallback? onTap;
  final bool enabled;

  @override
  Widget build(BuildContext context) {
    final detail = _accountDetail(account);
    return ListTile(
      enabled: enabled,
      selected: account.current,
      leading: CircleAvatar(radius: 14, child: Text(_initial(account.name))),
      title: Text(account.name, maxLines: 1, overflow: TextOverflow.ellipsis),
      subtitle: detail == null
          ? null
          : Text(detail, maxLines: 1, overflow: TextOverflow.ellipsis),
      trailing: account.current ? const Icon(Icons.check) : null,
      contentPadding: const EdgeInsets.symmetric(horizontal: Space.x4),
      onTap: onTap,
    );
  }
}

/// Settings' account card: the accounts signed in on this device, to use one or add another, as the drawer's workspace
/// switcher lists them (Tailscale's account menu). Using one starts the app over in it, which closes the sheet.
Future<void> showAccountSheet(BuildContext context) {
  final models = AppScope.of(context);
  return showModalBottomSheet<void>(
    context: context,
    isScrollControlled: true,
    useSafeArea: true,
    showDragHandle: true,
    builder: (_) => _AccountSheet(models),
  );
}

class _AccountSheet extends StatefulWidget {
  const _AccountSheet(this.models);

  final AppModels models;

  @override
  State<_AccountSheet> createState() => _AccountSheetState();
}

class _AccountSheetState extends State<_AccountSheet> {
  List<SavedAccount> _accounts = const [];

  /// The id being switched to ('+' for a new sign-in); the list waits while it is set.
  String? _busy;
  String? _error;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() async {
    try {
      final all = await widget.models.core.accounts();
      if (mounted) setState(() => _accounts = all);
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    }
  }

  /// Uses the account [id], or signs in one more for ''; the accounts already signed in stay.
  Future<void> _use(String id) async {
    if (_busy != null) return;
    setState(() {
      _busy = id.isEmpty ? '+' : id;
      _error = null;
    });
    try {
      await widget.models.switchAccount(id);
      // A switch already running makes this call return at once.
      if (mounted) {
        setState(() => _busy = null);
      }
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _busy = null;
        _error = errorText(e);
      });
      unawaited(_load()); // a removed or revoked account is not listed any more
    }
  }

  @override
  Widget build(BuildContext context) {
    final text = Theme.of(context).textTheme;
    final cs = Theme.of(context).colorScheme;
    return SafeArea(
      child: SingleChildScrollView(
        child: Column(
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
              child: Text('Accounts', style: text.titleMedium),
            ),
            if (_busy != null) const LinearProgressIndicator(),
            if (_error != null)
              Padding(
                padding: const EdgeInsets.symmetric(
                  horizontal: Space.x4,
                  vertical: Space.x2,
                ),
                child: Semantics(
                  liveRegion: true,
                  child: Text(
                    _error!,
                    style: text.bodyMedium?.copyWith(color: cs.error),
                  ),
                ),
              ),
            for (final a in _accounts)
              _AccountRow(
                a,
                enabled: _busy == null,
                onTap: a.current ? null : () => _use(a.id),
              ),
            ListTile(
              enabled: _busy == null,
              leading: const Icon(Icons.person_add_alt),
              title: const Text('Add account'),
              contentPadding: const EdgeInsets.symmetric(horizontal: Space.x4),
              onTap: () => _use(''),
            ),
            const SizedBox(height: Space.x4),
          ],
        ),
      ),
    );
  }
}

/// The accounts already signed in on this device, on the sign-in screen: one tap goes back to any of them, so adding
/// an account (or a revoked one) never strands the others. Nothing when there are none.
class SavedAccounts extends StatefulWidget {
  const SavedAccounts({super.key});

  @override
  State<SavedAccounts> createState() => _SavedAccountsState();
}

class _SavedAccountsState extends State<SavedAccounts> {
  List<SavedAccount> _accounts = const [];
  String? _busy;
  String? _error;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() async {
    try {
      final all = await AppScope.read(context).core.accounts();
      if (mounted) setState(() => _accounts = all);
    } catch (_) {
      // Signing in still works; the saved accounts show at the next start.
    }
  }

  Future<void> _use(SavedAccount a) async {
    setState(() {
      _busy = a.id;
      _error = null;
    });
    try {
      await AppScope.read(context).switchAccount(a.id);
    } catch (e) {
      if (mounted) {
        setState(() {
          _busy = null;
          _error = errorText(e);
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final others = [
      for (final a in _accounts)
        if (!a.current) a,
    ];
    if (others.isEmpty) return const SizedBox.shrink();
    final text = Theme.of(context).textTheme;
    final cs = Theme.of(context).colorScheme;
    return Padding(
      padding: const EdgeInsets.only(top: Space.x6),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Text(
            'Or continue with an account on this device',
            style: text.titleSmall,
          ),
          if (_busy != null)
            const Padding(
              padding: EdgeInsets.only(top: Space.x2),
              child: LinearProgressIndicator(),
            ),
          if (_error != null)
            Padding(
              padding: const EdgeInsets.only(top: Space.x2),
              child: Semantics(
                liveRegion: true,
                child: Text(
                  _error!,
                  style: text.bodyMedium?.copyWith(color: cs.error),
                ),
              ),
            ),
          for (final a in others)
            _AccountRow(a, enabled: _busy == null, onTap: () => _use(a)),
        ],
      ),
    );
  }
}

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

  /// The accounts signed in on this device; switching between them needs no new sign-in (Tailscale's switcher).
  List<SavedAccount> _accounts = const [];

  @override
  void initState() {
    super.initState();
    unawaited(widget.models.workspace.load());
    unawaited(_loadAccounts());
  }

  Future<void> _loadAccounts() async {
    try {
      final all = await widget.models.core.accounts();
      if (mounted) setState(() => _accounts = all);
    } catch (_) {
      // The account in use still shows; another try is the next open.
    }
  }

  /// Uses the account [id], or signs in one more for ''. On success the app starts over in it, which closes this
  /// sheet; the accounts already signed in stay.
  Future<void> _account(String id) async {
    setState(() {
      _busy = id.isEmpty ? '+' : id;
      _error = null;
      _sso = false;
    });
    try {
      await widget.models.switchAccount(id);
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _busy = null;
        _error = errorText(e);
      });
    }
  }

  Widget _accountList(TextStyle? title) => Column(
    mainAxisSize: MainAxisSize.min,
    crossAxisAlignment: CrossAxisAlignment.start,
    children: [
      Padding(
        padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x2),
        child: Text('Accounts', style: title),
      ),
      for (final a in _accounts)
        _AccountRow(
          a,
          enabled: _busy == null,
          onTap: a.current ? null : () => _account(a.id),
        ),
      ListTile(
        enabled: _busy == null,
        leading: const Icon(Icons.person_add_alt),
        title: const Text('Add account'),
        contentPadding: const EdgeInsets.symmetric(horizontal: Space.x4),
        onTap: () => _account(''),
      ),
      const Divider(),
    ],
  );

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
              _accountList(text.titleMedium),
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
