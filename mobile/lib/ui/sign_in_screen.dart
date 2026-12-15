import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/app_theme.dart';
import '../theme/tokens.dart';
import '../widgets/brand_screen.dart';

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
    return BrandScreen(
      child: AnimatedSize(
        duration: const Duration(milliseconds: 200),
        alignment: Alignment.topLeft,
        child: switch (_step) {
          _Step.idle => _Idle(
            onSignIn: _begin,
            notice: _models.session.notice,
            server: _models.session.customServer,
            onChooseServer: _chooseServer,
          ),
          _Step.starting => const _Starting(),
          _Step.waiting => _Waiting(
            code: _code!,
            onOpen: () => _open(_code!),
            onCancel: _cancel,
          ),
          _Step.failed => _Failed(message: _error ?? '', onRetry: _begin),
        },
      ),
    );
  }
}

class _Panel extends StatelessWidget {
  const _Panel({required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context) => Container(
    width: double.infinity,
    padding: const EdgeInsets.all(Space.x4),
    decoration: BoxDecoration(
      color: Colors.white.withValues(alpha: 0.15),
      borderRadius: BorderRadius.circular(Radii.lg),
    ),
    child: child,
  );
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
    final text = Theme.of(context).textTheme;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Semantics(
          header: true,
          child: Text(
            'Sign in to Paperboat',
            style: text.displaySmall?.copyWith(color: Colors.white),
          ),
        ),
        if (notice != null) ...[
          const SizedBox(height: Space.x4),
          _Panel(
            child: Semantics(
              liveRegion: true,
              child: Text(
                notice!,
                style: text.bodyMedium?.copyWith(color: Colors.white),
              ),
            ),
          ),
        ],
        const SizedBox(height: Space.x6),
        if (server.isNotEmpty) ...[
          const SizedBox(height: Space.x4),
          Text(
            'Server: $server',
            style: text.bodyMedium?.copyWith(color: Colors.white),
          ),
        ],
        const SizedBox(height: Space.x6),
        FilledButton(
          style: OnBrand.primary,
          onPressed: onSignIn,
          child: const Text('Sign in'),
        ),
        const SizedBox(height: Space.x3),
        TextButton(
          style: TextButton.styleFrom(foregroundColor: Colors.white),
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
      child: const LinearProgressIndicator(
        color: Colors.white,
        backgroundColor: Color(0x33FFFFFF),
      ),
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
    final text = Theme.of(context).textTheme;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Semantics(
          header: true,
          child: Text(
            'Enter this code',
            style: text.headlineSmall?.copyWith(color: Colors.white),
          ),
        ),
        const SizedBox(height: Space.x4),
        _Panel(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(
                'Code',
                style: text.bodySmall?.copyWith(color: Colors.white70),
              ),
              Semantics(
                label: 'Sign-in code ${code.userCode.split('').join(' ')}',
                excludeSemantics: true,
                child: SelectableText(
                  code.userCode,
                  style: text.displayMedium?.copyWith(
                    color: Colors.white,
                    letterSpacing: 2,
                  ),
                ),
              ),
              const SizedBox(height: Space.x3),
              SelectableText(
                code.verificationUri,
                style: AppText.mono().copyWith(color: Colors.white),
              ),
            ],
          ),
        ),
        const SizedBox(height: Space.x3),
        Text(
          'Approve only if the page shows this code.',
          style: text.bodyMedium?.copyWith(color: Colors.white),
        ),
        const SizedBox(height: Space.x4),
        Semantics(
          liveRegion: true,
          child: Row(
            children: [
              const SizedBox(
                width: 16,
                height: 16,
                child: CircularProgressIndicator(
                  strokeWidth: 2,
                  color: Colors.white,
                ),
              ),
              const SizedBox(width: Space.x3),
              Expanded(
                child: Text(
                  'Waiting for approval',
                  style: text.bodyMedium?.copyWith(color: Colors.white),
                ),
              ),
            ],
          ),
        ),
        const SizedBox(height: Space.x6),
        FilledButton(
          style: OnBrand.primary,
          onPressed: onOpen,
          child: const Text('Open sign-in page'),
        ),
        const SizedBox(height: Space.x3),
        FilledButton(
          style: OnBrand.secondary,
          onPressed: onCancel,
          child: const Text('Cancel'),
        ),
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
    final text = Theme.of(context).textTheme;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Semantics(
          header: true,
          child: Text(
            'Sign-in failed',
            style: text.headlineSmall?.copyWith(color: Colors.white),
          ),
        ),
        const SizedBox(height: Space.x3),
        Semantics(
          liveRegion: true,
          child: Text(
            message,
            style: text.bodyLarge?.copyWith(color: Colors.white),
          ),
        ),
        const SizedBox(height: Space.x6),
        FilledButton(
          style: OnBrand.primary,
          onPressed: onRetry,
          child: const Text('Try again'),
        ),
      ],
    );
  }
}
