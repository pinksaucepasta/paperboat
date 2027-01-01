import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/sheets.dart';
import '../widgets/shown.dart';

/// The core's code for what only waits for a team's company sign-in.
const companySignInCode = 'company_sign_in';

/// Signs the account in to [team] at its company, on the team's page in the console: true once the server says it is
/// done, on this phone or any other device. [asked]: the person already pressed Sign in.
Future<bool> signInAtCompany(
  BuildContext context,
  AppModels models,
  Workspace team, {
  bool asked = false,
}) async =>
    await showAppDialog<bool>(
      context,
      builder: (_) => _CompanySignIn(models, team, asked: asked),
    ) ??
    false;

class _CompanySignIn extends StatefulWidget {
  const _CompanySignIn(this.models, this.team, {required this.asked});

  final AppModels models;
  final Workspace team;
  final bool asked;

  @override
  State<_CompanySignIn> createState() => _CompanySignInState();
}

class _CompanySignInState extends State<_CompanySignIn> {
  /// Time for the company's page and the codes that are mailed on the way.
  static const _limit = Duration(minutes: 20);

  bool _waiting = false;
  bool _checking = false;
  bool _opening = false;
  Timer? _limitTimer;
  bool _late = false;

  /// The page's address, shown when this phone could not open it.
  String? _link;
  String? _error;

  @override
  void initState() {
    super.initState();
    widget.models.workspace.addListener(_read);
    if (widget.asked) unawaited(_open());
  }

  @override
  void dispose() {
    widget.models.workspace.removeListener(_read);
    _limitTimer?.cancel();
    super.dispose();
  }

  Future<void> _open() async {
    setState(() {
      _opening = true;
      _waiting = true;
      _error = null;
      _link = null;
    });
    // A phone that slept past the limit still asks once before it gives up.
    _late = false;
    _limitTimer?.cancel();
    _limitTimer = Timer(_limit, () => _late = true);
    final core = widget.models.core;
    String? page;
    try {
      final console = Uri.parse(await core.consoleUrl());
      page = console
          .replace(
            pathSegments: [
              ...console.pathSegments.where((s) => s.isNotEmpty),
              'login',
              'team',
              widget.team.id,
            ],
          )
          .toString();
      if (!mounted) return; // cancelled meanwhile
      await core.openBrowser(page);
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _link = page;
        _error = errorText(e);
        // Without the page there is nothing to wait for; with it, another device can open it.
        _waiting = page != null;
      });
    } finally {
      if (mounted) setState(() => _opening = false);
    }
  }

  /// Asks the server; no answer (no network) only means to ask again.
  Future<void> _check() async {
    if (!_waiting || _checking) return;
    _checking = true;
    await widget.models.workspace.load();
    _checking = false;
  }

  /// The list of workspaces was read, by [_check] or because the app came back.
  void _read() {
    if (!mounted || !_waiting) return;
    final team = widget.models.workspace.byId(widget.team.id);
    if (team == null) {
      _stop('You are not a member of ${widget.team.name} any more.');
    } else if (!team.needsSso) {
      _waiting = false;
      Navigator.of(context).pop(true);
    } else if (_late) {
      _stop('You did not finish the company sign-in in time.');
    }
  }

  void _stop(String why) => setState(() {
    _waiting = false;
    _link = null;
    _error = why;
  });

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final name = widget.team.name;
    final account = widget.models.session.account;
    final email = widget.models.settings.hideEmail(account?.id ?? '')
        ? ''
        : account?.email ?? '';
    return PollWhileShown(
      every: const Duration(seconds: 3),
      onTick: () => unawaited(_check()),
      child: AlertDialog(
        title: Text(
          _waiting ? 'Sign in to $name' : '$name needs company sign-in',
        ),
        scrollable: true,
        content: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(
              email.isEmpty
                  ? 'The sign-in page opens in your browser.'
                  : 'The sign-in page opens in your browser. Use the Paperboat account $email there.',
            ),
            if (_error != null)
              Padding(
                padding: const EdgeInsets.only(top: Space.x3),
                child: Semantics(
                  liveRegion: true,
                  child: Text(_error!, style: TextStyle(color: cs.error)),
                ),
              ),
            if (_link != null) CopyRow(label: 'Sign-in page', value: _link!),
            if (_waiting)
              Padding(
                padding: const EdgeInsets.only(top: Space.x4),
                child: Semantics(
                  liveRegion: true,
                  child: const Row(
                    children: [
                      SizedBox.square(
                        dimension: 24,
                        child: CircularProgressIndicator(strokeWidth: 3),
                      ),
                      SizedBox(width: Space.x3),
                      Expanded(child: Text('Waiting for your sign-in')),
                    ],
                  ),
                ),
              ),
          ],
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(context).pop(false),
            child: const Text('Cancel'),
          ),
          FilledButton(
            onPressed: _opening ? null : _open,
            child: Text(_waiting ? 'Open sign-in page' : 'Sign in'),
          ),
        ],
      ),
    );
  }
}

/// Across the top while the company sign-in of the team in use has run out, with the way to sign in again.
class CompanySignInBanner extends StatelessWidget {
  const CompanySignInBanner(this.models, {super.key});

  final AppModels models;

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: models.workspace,
    builder: (context, _) {
      final team = models.workspace.current;
      if (team == null || !team.needsSso) return const SizedBox.shrink();
      final cs = Theme.of(context).colorScheme;
      return Semantics(
        liveRegion: true,
        container: true,
        child: Container(
          width: double.infinity,
          color: cs.secondaryContainer,
          padding: const EdgeInsets.symmetric(
            horizontal: Space.x4,
            vertical: Space.x2,
          ),
          child: Row(
            children: [
              Icon(Icons.login, size: 18, color: cs.onSecondaryContainer),
              const SizedBox(width: Space.x3),
              Expanded(
                child: Text(
                  'Your company sign-in for ${team.name} has run out.',
                  style: Theme.of(context).textTheme.bodySmall
                      ?.copyWith(color: cs.onSecondaryContainer),
                ),
              ),
              TextButton(
                style: TextButton.styleFrom(
                  foregroundColor: cs.onSecondaryContainer,
                ),
                onPressed: () async {
                  if (await signInAtCompany(
                    context,
                    models,
                    team,
                    asked: true,
                  )) {
                    models.companySignedIn();
                  }
                },
                child: const Text('Sign in'),
              ),
            ],
          ),
        ),
      );
    },
  );
}
