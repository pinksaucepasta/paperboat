import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/brand_mark.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';

enum _Step { idle, starting, waiting, failed }

/// Device-code sign-in: shows the code, opens the page, waits for approval.
class SignInScreen extends StatefulWidget {
  const SignInScreen({super.key});

  @override
  State<SignInScreen> createState() => _SignInScreenState();
}

class _SignInScreenState extends State<SignInScreen> {
  _Step _step = _Step.idle;
  SignInStart? _code;
  String? _error;
  bool _cancelled = false;

  AppModels get _models => AppScope.of(context);

  Future<void> _begin() async {
    final models = _models;
    setState(() {
      _step = _Step.starting;
      _error = null;
      _cancelled = false;
    });
    try {
      final start = await models.core.signInStart();
      if (!mounted) return;
      setState(() {
        _code = start;
        _step = _Step.waiting;
      });
      unawaited(_open(start));
      final account = await models.core.signInWait();
      if (mounted) models.enter(account);
    } catch (e) {
      if (!mounted) return;
      if (_cancelled && errorCode(e) == 'cancelled') {
        setState(() => _step = _Step.idle);
      } else {
        setState(() {
          _error = errorText(e);
          _step = _Step.failed;
        });
      }
    }
  }

  /// Phones open the page at once; a TV without a browser keeps showing the code and address.
  Future<void> _open(SignInStart start) async {
    _models.haptics.selection();
    try {
      await _models.core.openBrowser(start.verificationUriComplete);
    } catch (_) {
      // The address stays on screen to type elsewhere.
    }
  }

  Future<void> _chooseServer() async {
    final models = _models;
    await showDialog<void>(
      context: context,
      builder: (_) => AppScope(models: models, child: const _ServerDialog()),
    );
    // The dialog's scope is its own route's; the sign-in screen redraws the chosen server.
    if (mounted) setState(() {});
  }

  void _cancel() {
    _cancelled = true;
    unawaited(_models.core.signInCancel().catchError((Object _) {}));
  }

  @override
  Widget build(BuildContext context) {
    final (String title, Widget panel) = switch (_step) {
      _Step.idle => (
        'Sign in to Paperboat',
        _Idle(
          onSignIn: _begin,
          notice: _models.session.notice,
          server: _models.session.customServer,
          onChooseServer: _chooseServer,
        ),
      ),
      _Step.starting => ('Sign in to Paperboat', const _Starting()),
      _Step.waiting => (
        'Enter this code',
        _Waiting(code: _code!, onOpen: () => _open(_code!), onCancel: _cancel),
      ),
      _Step.failed => (
        'Sign-in failed',
        _Failed(message: _error ?? '', onRetry: _begin),
      ),
    };
    return _Frame(
      title: title,
      child: AnimatedSize(
        duration: const Duration(milliseconds: 200),
        alignment: Alignment.topLeft,
        child: panel,
      ),
    );
  }
}

/// The lockup and the name of the step above the controls, on the theme's own surface.
class _Frame extends StatelessWidget {
  const _Frame({required this.title, required this.child});

  final String title;
  final Widget child;

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      body: SafeArea(
        child: FocusTraversalGroup(
          child: SingleChildScrollView(
            padding: const EdgeInsets.all(Space.x6),
            child: Center(
              child: ConstrainedBox(
                constraints: const BoxConstraints(maxWidth: 480),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    const BrandLockup(size: 24),
                    const SizedBox(height: Space.x8),
                    Semantics(
                      header: true,
                      child: Text(
                        title,
                        style: Theme.of(context).textTheme.headlineLarge,
                      ),
                    ),
                    const SizedBox(height: Space.x6),
                    child,
                  ],
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _Idle extends StatelessWidget {
  const _Idle({
    required this.onSignIn,
    this.notice,
    this.server = '',
    required this.onChooseServer,
  });

  final VoidCallback onSignIn;
  final String? notice;

  /// The server the user chose instead of Paperboat's ('' when none).
  final String server;
  final VoidCallback onChooseServer;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        if (notice != null) ...[
          Semantics(
            liveRegion: true,
            child: ReasonCard(icon: Icons.info_outline, title: notice!),
          ),
          const SizedBox(height: Space.x4),
        ],
        Text(
          'You approve this device in your browser.',
          style: text.bodyLarge?.copyWith(color: cs.onSurfaceVariant),
        ),
        if (server.isNotEmpty) ...[
          const SizedBox(height: Space.x3),
          Text(
            'Server: $server',
            style: AppText.mono(size: 13).copyWith(color: cs.onSurface),
          ),
        ],
        const SizedBox(height: Space.x6),
        FilledButton(onPressed: onSignIn, child: const Text('Sign in')),
        const SizedBox(height: Space.x2),
        TextButton(
          onPressed: onChooseServer,
          child: Text(
            server.isEmpty ? 'Use a different server' : 'Change server',
          ),
        ),
      ],
    );
  }
}

/// Asks for a self-hosted or test server's address; the core checks it answers as a Paperboat server.
class _ServerDialog extends StatefulWidget {
  const _ServerDialog();

  @override
  State<_ServerDialog> createState() => _ServerDialogState();
}

class _ServerDialogState extends State<_ServerDialog> {
  final _address = TextEditingController();
  bool _busy = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    _address.text = AppScope.read(context).session.customServer;
  }

  @override
  void dispose() {
    _address.dispose();
    super.dispose();
  }

  Future<void> _use(String url) async {
    final models = AppScope.read(context);
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await models.chooseServer(url.trim());
      if (mounted) Navigator.of(context).pop();
    } catch (e) {
      if (mounted) {
        setState(() {
          _busy = false;
          _error = errorText(e);
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final custom = AppScope.of(context).session.customServer.isNotEmpty;
    return AlertDialog(
      title: const Text('Use a different server'),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Text(
            'For a self-hosted Paperboat server. Signing out returns this device to Paperboat’s server.',
          ),
          const SizedBox(height: Space.x3),
          TextField(
            controller: _address,
            enabled: !_busy,
            autofocus: true,
            keyboardType: TextInputType.url,
            autocorrect: false,
            decoration: InputDecoration(
              labelText: 'Server address',
              hintText: 'https://paperboat.example.com',
              errorText: _error,
              errorMaxLines: 3,
            ),
            onSubmitted: _busy ? null : _use,
          ),
        ],
      ),
      actions: [
        if (custom)
          TextButton(
            onPressed: _busy ? null : () => _use(''),
            child: const Text('Use Paperboat’s server'),
          ),
        TextButton(
          onPressed: _busy ? null : () => Navigator.of(context).pop(),
          child: const Text('Cancel'),
        ),
        FilledButton(
          onPressed: _busy ? null : () => _use(_address.text),
          child: Text(_busy ? 'Checking…' : 'Use server'),
        ),
      ],
    );
  }
}

class _Starting extends StatelessWidget {
  const _Starting();

  @override
  Widget build(BuildContext context) {
    return Semantics(
      liveRegion: true,
      label: 'Getting a sign-in code',
      child: const Center(child: LoadingIndicator()),
    );
  }
}

class _Waiting extends StatelessWidget {
  const _Waiting({
    required this.code,
    required this.onOpen,
    required this.onCancel,
  });

  final SignInStart code;
  final VoidCallback onOpen;
  final VoidCallback onCancel;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Card.filled(
          margin: EdgeInsets.zero,
          child: Padding(
            padding: const EdgeInsets.all(Space.x4),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  'Code',
                  style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
                ),
                Row(
                  children: [
                    Expanded(
                      child: Semantics(
                        label:
                            'Sign-in code ${code.userCode.split('').join(' ')}',
                        excludeSemantics: true,
                        child: SelectableText(
                          code.userCode,
                          style: text.displayMedium?.copyWith(letterSpacing: 2),
                        ),
                      ),
                    ),
                    IconButton(
                      tooltip: 'Copy code',
                      onPressed: () =>
                          copyText(context, code.userCode, 'sign-in code'),
                      icon: const Icon(Icons.content_copy, size: 20),
                    ),
                  ],
                ),
                const SizedBox(height: Space.x2),
                SelectableText(
                  code.verificationUri,
                  style: AppText.mono(size: 13)
                      .copyWith(color: cs.onSurfaceVariant),
                ),
              ],
            ),
          ),
        ),
        const SizedBox(height: Space.x3),
        Text(
          'Approve only if the page shows this code.',
          style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
        ),
        const SizedBox(height: Space.x4),
        Semantics(
          liveRegion: true,
          child: Row(
            children: [
              const SizedBox.square(
                dimension: 24,
                child: CircularProgressIndicator(strokeWidth: 3),
              ),
              const SizedBox(width: Space.x3),
              Expanded(
                child: Text('Waiting for approval', style: text.bodyMedium),
              ),
            ],
          ),
        ),
        const SizedBox(height: Space.x6),
        FilledButton(onPressed: onOpen, child: const Text('Open sign-in page')),
        const SizedBox(height: Space.x3),
        OutlinedButton(onPressed: onCancel, child: const Text('Cancel')),
      ],
    );
  }
}

class _Failed extends StatelessWidget {
  const _Failed({required this.message, required this.onRetry});

  final String message;
  final VoidCallback onRetry;

  @override
  Widget build(BuildContext context) {
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Semantics(
          liveRegion: true,
          child: ReasonCard(
            icon: Icons.error_outline,
            title: message,
            tone: ReasonTone.error,
          ),
        ),
        const SizedBox(height: Space.x6),
        FilledButton(onPressed: onRetry, child: const Text('Try again')),
      ],
    );
  }
}
