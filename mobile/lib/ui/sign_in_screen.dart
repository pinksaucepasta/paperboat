import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/core.dart';
import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/app_theme.dart';
import '../theme/motion.dart';
import '../theme/space.dart';
import '../widgets/brand_mark.dart';
import '../widgets/copy.dart';
import '../widgets/qr_view.dart';
import '../widgets/protected_screen.dart';
import '../widgets/reason_card.dart';
import '../widgets/sheets.dart';
import 'workspace_switcher.dart';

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

  /// Counts the sign-ins begun and cancelled: an answer from an earlier one is ignored.
  int _attempt = 0;

  /// The page opened in this device's browser. Where it could not (a TV), the way through another device shows at once.
  bool _browser = true;

  /// What this device is called in the console's machine list: the model name until the person types another.
  final _name = TextEditingController();

  AppModels get _models => AppScope.of(context);

  late final _link = AppScope.read(context).serverLink;

  @override
  void initState() {
    super.initState();
    _link.addListener(_takeServerLink);
    WidgetsBinding.instance.addPostFrameCallback((_) => _takeServerLink());
    // The model name is the first suggestion; the person may type over it before it arrives.
    unawaited(
      AppScope.read(context).core
          .appInfo()
          .then((info) {
            if (mounted && _name.text.isEmpty) _name.text = info.deviceName;
          })
          .catchError((Object _) {}),
    );
  }

  @override
  void dispose() {
    _link.removeListener(_takeServerLink);
    _name.dispose();
    super.dispose();
  }

  Future<void> _begin() async {
    final models = _models;
    final attempt = ++_attempt;
    setState(() {
      _step = _Step.starting;
      _error = null;
    });
    try {
      final typed = _name.text.trim();
      final start = await models.core.signInStart(
        deviceName: typed.isEmpty ? null : typed,
      );
      if (!mounted || attempt != _attempt) {
        // Cancelled while the code was being fetched: the core must not keep waiting for it.
        if (mounted && _step == _Step.idle) _cancel();
        return;
      }
      setState(() {
        _code = start;
        _step = _Step.waiting;
      });
      unawaited(_open(start));
      final account = await models.core.signInWait();
      if (!mounted) return;
      models.enter(account);
    } catch (e) {
      if (!mounted || attempt != _attempt) return;
      setState(() {
        _error = errorText(e);
        _step = _Step.failed;
      });
    }
  }

  /// Phones open the page at once.
  Future<void> _open(SignInStart start) async {
    _models.haptics.selection();
    var opened = true;
    try {
      await _models.core.openBrowser(start.verificationUriComplete);
    } catch (_) {
      opened = false;
    }
    if (mounted) setState(() => _browser = opened);
  }

  /// The server dialog is open: a link must not put another over it, under the same button.
  bool _choosing = false;

  /// A link's address opens the server dialog filled in: the person reads it and agrees, or not. One that arrives
  /// during a sign-in or while the dialog is open is forgotten.
  void _takeServerLink() {
    final link = _models.serverLink.value;
    if (link == null || !mounted) return;
    _models.serverLink.value = null;
    if (_choosing || _step == _Step.starting || _step == _Step.waiting) return;
    setState(() => _step = _Step.idle);
    unawaited(_chooseServer(link));
  }

  Future<void> _chooseServer([String? link]) async {
    final models = _models;
    _choosing = true;
    await showAppDialog<void>(
      context,
      builder: (_) => AppScope(
        models: models,
        child: _ServerDialog(link: link),
      ),
    );
    _choosing = false;
    // The dialog's scope is its own route's; the sign-in screen redraws the chosen server.
    if (mounted) setState(() {});
  }

  void _cancel() {
    _attempt++;
    setState(() => _step = _Step.idle);
    unawaited(_models.core.signInCancel().catchError((Object _) {}));
  }

  @override
  Widget build(BuildContext context) {
    final (String title, Widget body, Widget bottom) = switch (_step) {
      _Step.idle => (
        'Sign in to Paperboat',
        Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            _Idle(
              notice: _models.session.notice,
              server: _models.session.customServer,
            ),
            const SavedAccounts(),
          ],
        ),
        _IdleActions(
          onSignIn: _begin,
          name: _name,
          server: _models.session.customServer,
          onChooseServer: () => _chooseServer(),
        ),
      ),
      _Step.starting => (
        'Sign in to Paperboat',
        const _Starting(),
        _CancelAction(onCancel: _cancel),
      ),
      _Step.waiting => (
        'Approve this phone',
        // Anyone who sees the code can approve it for their own account.
        ProtectedScreen(
          level: ScreenProtection.secure,
          child: _Waiting(code: _code!, elsewhere: !_browser),
        ),
        _WaitingActions(onOpen: () => _open(_code!), onCancel: _cancel),
      ),
      _Step.failed => (
        'Sign in to Paperboat',
        ProblemCard(
          title: 'Sign-in failed',
          message: _error,
          onRetry: _begin,
          retryLabel: 'Try again',
        ),
        OutlinedButton(
          onPressed: () => setState(() => _step = _Step.idle),
          child: const Text('Back'),
        ),
      ),
    };
    // Back leaves the step, not the app.
    return PopScope(
      canPop: _step == _Step.idle,
      onPopInvokedWithResult: (didPop, _) {
        if (!didPop) _cancel();
      },
      child: _Frame(title: title, bottom: bottom, child: body),
    );
  }
}

/// The lockup and the name of the step in the middle of the screen, the controls at the bottom within thumb reach, as
/// Android sign-in screens do. [bottom] is the controls; the middle is [child] (the step's explanation). All of it
/// scrolls where it does not fit: a phone on its side, a keyboard, large text.
class _Frame extends StatelessWidget {
  const _Frame({
    required this.title,
    required this.child,
    required this.bottom,
  });

  final String title;
  final Widget child;
  final Widget bottom;

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      body: SafeArea(
        child: FocusTraversalGroup(
          child: LayoutBuilder(
            builder: (context, room) => SingleChildScrollView(
              child: Center(
                child: ConstrainedBox(
                  constraints: BoxConstraints(
                    maxWidth: 480,
                    minHeight: room.maxHeight,
                  ),
                  child: Padding(
                    padding: const EdgeInsets.all(Space.x6),
                    child: Column(
                      mainAxisAlignment: MainAxisAlignment.spaceBetween,
                      children: [
                        const SizedBox.shrink(),
                        Column(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            const BrandLockup(size: 24),
                            const SizedBox(height: Space.x6),
                            Semantics(
                              header: true,
                              child: Text(
                                title,
                                textAlign: TextAlign.center,
                                style: Theme.of(context)
                                    .textTheme
                                    .headlineLarge,
                              ),
                            ),
                            const SizedBox(height: Space.x3),
                            AnimatedSize(
                              duration: Motion.of(context, Motion.short4),
                              child: child,
                            ),
                            const SizedBox(height: Space.x6),
                          ],
                        ),
                        SizedBox(width: double.infinity, child: bottom),
                      ],
                    ),
                  ),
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
  const _Idle({this.notice, this.server = ''});

  final String? notice;

  /// The server the user chose instead of Paperboat's ('' when none).
  final String server;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Column(
      children: [
        if (notice != null) ...[
          Semantics(
            liveRegion: true,
            child: ReasonCard(icon: Icons.info_outline, title: notice!),
          ),
          const SizedBox(height: Space.x4),
        ],
        Text(
          'Approve this phone in your browser.',
          textAlign: TextAlign.center,
          style: text.bodyLarge?.copyWith(color: cs.onSurfaceVariant),
        ),
        if (server.isNotEmpty) ...[
          const SizedBox(height: Space.x3),
          Text(
            'Server: $server',
            textAlign: TextAlign.center,
            style: AppText.mono(size: 13).copyWith(color: cs.onSurface),
          ),
        ],
      ],
    );
  }
}

class _IdleActions extends StatelessWidget {
  const _IdleActions({
    required this.onSignIn,
    required this.name,
    required this.server,
    required this.onChooseServer,
  });

  /// The device's name, filled with the model name; shown in the console's machine list.
  final TextEditingController name;
  final VoidCallback onSignIn;
  final String server;
  final VoidCallback onChooseServer;

  @override
  Widget build(BuildContext context) {
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        TextField(
          controller: name,
          maxLength: 120,
          textInputAction: TextInputAction.done,
          decoration: const InputDecoration(
            border: OutlineInputBorder(),
            labelText: 'Machine name',
            helperText:
                'Shown in your list of machines. You can change it later.',
            helperMaxLines: 2,
            counterText: '',
          ),
        ),
        const SizedBox(height: Space.x3),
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
  const _ServerDialog({this.link});

  /// The address a link asked for, null when the person opened the dialog.
  final String? link;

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
    _address.text = widget.link ?? AppScope.read(context).session.customServer;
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
      final typed = url.trim();
      await models.chooseServer(
        typed.isEmpty || typed.contains('://') ? typed : 'https://$typed',
      );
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
      title: Text(
        widget.link == null ? 'Use a different server' : 'Use this server?',
      ),
      scrollable: true,
      content: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            widget.link == null
                ? 'For a self-hosted Paperboat server. This phone remembers it, also after you sign out.'
                : 'A link asks this phone to sign in to this server. Use it only if it is yours or your team’s.',
          ),
          const SizedBox(height: Space.x3),
          TextField(
            controller: _address,
            enabled: !_busy,
            autofocus: widget.link == null,
            keyboardType: TextInputType.url,
            // A link's address is read in full, not scrolled out of sight.
            maxLines: widget.link == null ? 1 : null,
            textInputAction: TextInputAction.done,
            autocorrect: false,
            decoration: InputDecoration(
              border: const OutlineInputBorder(),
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

class _CancelAction extends StatelessWidget {
  const _CancelAction({required this.onCancel});

  final VoidCallback onCancel;

  @override
  Widget build(BuildContext context) =>
      OutlinedButton(onPressed: onCancel, child: const Text('Cancel'));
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
  const _Waiting({required this.code, required this.elsewhere});

  final SignInStart code;

  /// This device cannot open the page: the QR code and address show without asking.
  final bool elsewhere;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Text(
          'Approve only if the page shows this code.',
          textAlign: TextAlign.center,
          style: text.bodyLarge?.copyWith(color: cs.onSurfaceVariant),
        ),
        const SizedBox(height: Space.x4),
        Card.filled(
          margin: EdgeInsets.zero,
          child: Padding(
            padding: const EdgeInsets.all(Space.x4),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Expanded(
                      child: Semantics(
                        label:
                            'Sign-in code ${code.userCode.split('').join(' ')}',
                        excludeSemantics: true,
                        // The code is read as one word: smaller rather than on two lines.
                        child: FittedBox(
                          fit: BoxFit.scaleDown,
                          alignment: Alignment.centerLeft,
                          child: SelectableText(
                            code.userCode,
                            maxLines: 1,
                            style: text.displayMedium?.copyWith(
                              letterSpacing: 2,
                            ),
                          ),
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
              ],
            ),
          ),
        ),
        const SizedBox(height: Space.x3),
        if (code.expiresIn > 0)
          Text(
            'This code expires in ${(code.expiresIn / 60).ceil()} min.',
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
        const SizedBox(height: Space.x2),
        ExpansionTile(
          key: ValueKey(elsewhere),
          initiallyExpanded: elsewhere,
          title: const Text('Use another device'),
          shape: const Border(),
          collapsedShape: const Border(),
          tilePadding: EdgeInsets.zero,
          children: [
            QrView(
              data: code.verificationUriComplete,
              size: 168,
              label: 'QR code of the sign-in page. Scan it with a phone to approve there.',
            ),
            const SizedBox(height: Space.x3),
            Text(
              'Scan this with a phone, or enter the code at',
              textAlign: TextAlign.center,
              style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
            ),
            SelectableText(
              code.verificationUri,
              textAlign: TextAlign.center,
              style: AppText.mono(size: 13).copyWith(color: cs.onSurface),
            ),
          ],
        ),
      ],
    );
  }
}

class _WaitingActions extends StatelessWidget {
  const _WaitingActions({required this.onOpen, required this.onCancel});

  final VoidCallback onOpen;
  final VoidCallback onCancel;

  @override
  Widget build(BuildContext context) {
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        FilledButton(onPressed: onOpen, child: const Text('Open sign-in page')),
        const SizedBox(height: Space.x3),
        OutlinedButton(onPressed: onCancel, child: const Text('Cancel')),
      ],
    );
  }
}
