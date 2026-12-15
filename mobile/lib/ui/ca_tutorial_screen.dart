import 'package:material_ui/material_ui.dart';

import '../theme/icons.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/machines_model.dart';
import '../theme/tokens.dart';
import '../widgets/copy.dart';
import '../widgets/states.dart';

/// Step by step: put the machine certificate in Android's user store so browsers trust machine names.
class CaTutorialScreen extends StatefulWidget {
  const CaTutorialScreen({super.key});

  @override
  State<CaTutorialScreen> createState() => _CaTutorialScreenState();
}

class _CaTutorialScreenState extends State<CaTutorialScreen>
    with WidgetsBindingObserver {
  LoadState _state = LoadState.loading;
  CaInfo? _info;
  String? _error;
  String? _savedAs;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _fetch();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  // Back from Android's settings: show whether the certificate is now installed.
  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) _fetch();
  }

  Future<void> _fetch() async {
    try {
      final info = await AppScope.read(context).core.caInfo();
      if (!mounted) return;
      setState(() {
        _info = info;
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

  void _retry() {
    setState(() => _state = LoadState.loading);
    _fetch();
  }

  Future<void> _save() async {
    try {
      final name = await AppScope.of(context).core.caSave();
      if (mounted) setState(() => _savedAs = name);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  Future<void> _openSettings() async {
    try {
      await AppScope.of(context).core.openSecuritySettings();
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(title: const Text('Trust machine names')),
      body: FocusTraversalGroup(
        child: switch (_state) {
          LoadState.loading => const Center(child: CircularProgressIndicator()),
          LoadState.failed => LoadError(
            what: 'the certificate',
            message: _error,
            onRetry: _retry,
          ),
          LoadState.ready => _steps(context, _info!),
        },
      ),
    );
  }

  Widget _steps(BuildContext context, CaInfo info) {
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    final muted = text.bodyMedium?.copyWith(color: t.mutedForeground);
    final installed = info.installed;
    return ListView(
      padding: const EdgeInsets.symmetric(vertical: Space.x4),
      children: [
        _Step(
          number: 1,
          title: 'Save the certificate',
          body: _savedAs == null ? null : 'Saved as $_savedAs in Downloads.',
          action: FilledButton(
            onPressed: _save,
            child: Text(_savedAs == null ? 'Save certificate' : 'Save again'),
          ),
        ),
        _Step(
          number: 2,
          title: 'Open Android’s security settings',
          body:
              'Go to Security & privacy, then More security settings, '
              'then Encryption & credentials.',
          action: OutlinedButton(
            onPressed: _openSettings,
            child: const Text('Open settings'),
          ),
        ),
        const _Step(
          number: 3,
          title: 'Install the certificate',
          body: 'Choose Install a certificate, then CA certificate, then Install anyway.',
        ),
        const _Step(
          number: 4,
          title: 'Pick the file',
          body: 'Pick Paperboat-local-CA.crt from Downloads.',
        ),
        if (info.fingerprint.isNotEmpty)
          CopyRow(label: 'Fingerprint', value: info.fingerprint),
        if (installed != null)
          Padding(
            padding: const EdgeInsets.all(Space.x4),
            child: Row(
              children: [
                Icon(
                  installed ? PhIcons.check : PhIcons.info,
                  size: 20,
                  color: installed ? t.success : t.mutedForeground,
                ),
                const SizedBox(width: Space.x2),
                Expanded(
                  child: Text(
                    installed ? 'Certificate installed' : 'Not installed yet',
                    style: text.bodyMedium,
                  ),
                ),
              ],
            ),
          ),
        const Divider(),
        Padding(
          padding: const EdgeInsets.all(Space.x4),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Semantics(
                header: true,
                child: Text('Good to know', style: text.titleMedium),
              ),
              const SizedBox(height: Space.x3),
              Text('Chrome trusts the certificate.', style: muted),
              const SizedBox(height: Space.x2),
              Text(
                'Firefox needs its “third-party certificates” setting turned on.',
                style: muted,
              ),
              const SizedBox(height: Space.x2),
              Text(
                'Other apps do not trust user certificates on Android 7 and later. '
                'In apps like Jellyfin, use http:// or the machine’s address.',
                style: muted,
              ),
              const SizedBox(height: Space.x2),
              Text(
                'If Android’s Private DNS is set to a provider, machine names do not resolve. '
                'Use addresses instead.',
                style: muted,
              ),
            ],
          ),
        ),
      ],
    );
  }
}

class _Step extends StatelessWidget {
  const _Step({
    required this.number,
    required this.title,
    this.body,
    this.action,
  });

  final int number;
  final String title;
  final String? body;
  final Widget? action;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    return Padding(
      padding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x3,
      ),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          ExcludeSemantics(
            child: Container(
              width: 28,
              height: 28,
              alignment: Alignment.center,
              decoration: BoxDecoration(
                shape: BoxShape.circle,
                color: t.accent,
              ),
              child: Text('$number', style: text.labelMedium),
            ),
          ),
          const SizedBox(width: Space.x3),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Semantics(
                  header: true,
                  label: 'Step $number: $title',
                  excludeSemantics: true,
                  child: Text(title, style: text.titleMedium),
                ),
                if (body != null) ...[
                  const SizedBox(height: Space.x1),
                  Text(
                    body!,
                    style: text.bodyMedium?.copyWith(color: t.mutedForeground),
                  ),
                ],
                if (action != null) ...[
                  const SizedBox(height: Space.x3),
                  action!,
                ],
              ],
            ),
          ),
        ],
      ),
    );
  }
}
