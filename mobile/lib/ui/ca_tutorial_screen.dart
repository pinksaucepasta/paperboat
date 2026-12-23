import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/machines_model.dart' show LoadState;
import '../theme/space.dart';
import '../widgets/async_content.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';
import '../widgets/row_skeletons.dart';
import '../widgets/section_header.dart';
import '../widgets/states.dart';

/// Browser HTTPS: whether this device's certificate is installed, and the steps to install it so Chrome trusts
/// machine names. The state comes from Android itself and updates when the person returns from its settings.
class CaTutorialScreen extends StatefulWidget {
  const CaTutorialScreen({super.key});

  @override
  State<CaTutorialScreen> createState() => _CaTutorialScreenState();
}

class _CaTutorialScreenState extends State<CaTutorialScreen>
    with WidgetsBindingObserver {
  // The certificate the app knew last shows at once; the check behind it only updates it.
  late bool _loading = AppScope.read(context).cert.info == null;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _refresh();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  // Back from Android's settings: show whether the certificate is now installed.
  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) _refresh();
  }

  Future<void> _refresh() async {
    await AppScope.read(context).cert.refresh();
    if (mounted) setState(() => _loading = false);
  }

  Future<void> _save() async {
    try {
      final name = await AppScope.of(context).core.caSave();
      if (mounted) AppScope.read(context).cert.markSaved(name);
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
    final cert = AppScope.of(context).cert;
    return Scaffold(
      appBar: AppBar(title: const Text('Browser HTTPS')),
      body: FocusTraversalGroup(
        child: ListenableBuilder(
          listenable: cert,
          builder: (context, _) {
            final info = cert.info;
            return AsyncContent(
              state: _loading
                  ? LoadState.loading
                  : info == null
                  ? LoadState.failed
                  : LoadState.ready,
              skeleton: const LinesSkeleton(),
              failed: (context) => LoadError(
                what: 'the certificate',
                message: cert.error,
                onRetry: () {
                  setState(() => _loading = true);
                  _refresh();
                },
              ),
              ready: (context) => _content(context, info!),
            );
          },
        ),
      ),
    );
  }

  Widget _status(BuildContext context, bool? installed) {
    final (
      IconData icon,
      String title,
      String fix,
      ReasonTone tone,
    ) = switch (installed) {
      true => (
        Icons.check_circle_outline,
        'Certificate installed',
        'Machine names open over https in Chrome.',
        ReasonTone.success,
      ),
      false => (
        Icons.error_outline,
        'Certificate not installed',
        'Machine names open over http until you install it.',
        ReasonTone.neutral,
      ),
      null => (
        Icons.info_outline,
        'Android does not say if it is installed',
        'Follow the steps, then come back here.',
        ReasonTone.neutral,
      ),
    };
    return Padding(
      padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
      child: Semantics(
        liveRegion: true,
        child: ReasonCard(icon: icon, title: title, fix: fix, tone: tone),
      ),
    );
  }

  List<Widget> _steps(bool? installed, String? domain) {
    final done = installed == true;
    final savedAs = AppScope.read(context).cert.savedAs;
    return [
      _Step(
        number: 1,
        title: 'Save the certificate',
        done: savedAs != null || done,
        body: savedAs == null
            ? null
            : 'Saved in your Downloads folder as $savedAs.',
        action: savedAs != null || done
            ? OutlinedButton(
                onPressed: _save,
                child: Text(
                  savedAs == null ? 'Save certificate' : 'Save again',
                ),
              )
            : FilledButton(
                onPressed: _save,
                child: const Text('Save certificate'),
              ),
      ),
      _Step(
        number: 2,
        title: 'Open Android’s settings and choose CA certificate',
        done: done,
        body:
            'Follow this path in Settings. Android 15 says “More security & privacy”. '
            'If you cannot find it, search Settings for “Install a certificate”.',
        action: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            const _Path([
              'Settings',
              'Security & privacy',
              'More security settings',
              'Encryption & credentials',
              'Install a certificate',
              'CA certificate',
            ]),
            const SizedBox(height: Space.x3),
            Text(
              'Not “VPN & app user certificate” and not “Wi-Fi certificate”. '
              'Only CA certificate makes Chrome trust Paperboat’s names.',
              style: Theme.of(context).textTheme.bodyMedium?.copyWith(
                color: Theme.of(context).colorScheme.onSurfaceVariant,
              ),
            ),
            const SizedBox(height: Space.x3),
            if (savedAs == null || done)
              OutlinedButton(
                onPressed: _openSettings,
                child: const Text('Open settings'),
              )
            else
              FilledButton(
                onPressed: _openSettings,
                child: const Text('Open settings'),
              ),
          ],
        ),
      ),
      _Step(
        number: 3,
        title: 'Tap Install anyway and pick the file',
        done: done,
        last: true,
        body:
            'Android warns “Your data won’t be private” for every certificate you '
            'install yourself. That is expected. This certificate can only sign '
            '${domain == null ? 'your machines’ names' : 'names under $domain'}. Then pick '
            '${savedAs ?? 'Paperboat-local-CA.crt'} from Downloads. '
            'This page then shows it installed.',
      ),
    ];
  }

  Widget _content(BuildContext context, CaInfo info) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final muted = text.bodyMedium?.copyWith(color: cs.onSurfaceVariant);
    final installed = info.installed;
    return ListView(
      padding: Space.screen(context),
      children: [
        _status(context, installed),
        if (installed == true)
          // Done: the steps wait behind a row, so the page is not a to-do list for something already finished.
          ExpansionTile(
            title: const Text('Install again'),
            shape: const Border(),
            collapsedShape: const Border(),
            children: _steps(installed, info.domain),
          )
        else ...[
          const SectionHeader('Steps'),
          ..._steps(installed, info.domain),
        ],
        if (info.fingerprint.isNotEmpty)
          Padding(
            padding: const EdgeInsets.only(top: Space.x4),
            child: CopyRow(label: 'Fingerprint', value: info.fingerprint),
          ),
        ExpansionTile(
          title: const Text('Good to know'),
          subtitle: const Text('Firefox, other apps and Chrome’s questions'),
          shape: const Border(),
          collapsedShape: const Border(),
          children: [
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: Space.x4),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text('Chrome trusts the certificate.', style: muted),
                  const SizedBox(height: Space.x2),
                  Text(
                    'If Chrome asks “Connect to nearby devices?”, tap Continue, then Allow. '
                    'If you said no: Settings > Apps > Chrome > Permissions > Nearby devices > Allow.',
                    style: muted,
                  ),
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
        ),
      ],
    );
  }
}

/// A numbered step on a vertical line; the number becomes a check once it is done.
class _Step extends StatelessWidget {
  const _Step({
    required this.number,
    required this.title,
    this.body,
    this.action,
    this.done = false,
    this.last = false,
  });

  final int number;
  final String title;
  final String? body;
  final Widget? action;
  final bool done;
  final bool last;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return IntrinsicHeight(
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          const SizedBox(width: Space.x4),
          Column(
            children: [
              ExcludeSemantics(
                child: Container(
                  width: 28,
                  height: 28,
                  alignment: Alignment.center,
                  decoration: BoxDecoration(
                    shape: BoxShape.circle,
                    color: done ? cs.primary : cs.secondaryContainer,
                  ),
                  child: done
                      ? Icon(Icons.check, size: 16, color: cs.onPrimary)
                      : Text('$number', style: text.labelMedium),
                ),
              ),
              if (!last)
                Expanded(child: Container(width: 1, color: cs.outlineVariant)),
            ],
          ),
          const SizedBox(width: Space.x3),
          Expanded(
            child: Padding(
              padding: EdgeInsets.only(
                top: Space.x1,
                right: Space.x4,
                bottom: last ? 0 : Space.x4,
              ),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Semantics(
                    header: true,
                    label: 'Step $number: $title${done ? ', done' : ''}',
                    excludeSemantics: true,
                    child: Text(title, style: text.titleMedium),
                  ),
                  if (body != null) ...[
                    const SizedBox(height: Space.x1),
                    Text(
                      body!,
                      style: text.bodyMedium?.copyWith(
                        color: cs.onSurfaceVariant,
                      ),
                    ),
                  ],
                  if (action != null) ...[
                    const SizedBox(height: Space.x3),
                    action!,
                  ],
                ],
              ),
            ),
          ),
        ],
      ),
    );
  }
}

/// A path through Android's settings, each place a chip-like word and an arrow between: exact, and quick to follow.
class _Path extends StatelessWidget {
  const _Path(this.places);

  final List<String> places;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Wrap(
      crossAxisAlignment: WrapCrossAlignment.center,
      spacing: Space.x1,
      runSpacing: Space.x1,
      children: [
        for (var i = 0; i < places.length; i++) ...[
          if (i > 0)
            Icon(Icons.arrow_forward, size: 16, color: cs.onSurfaceVariant),
          Text(
            places[i],
            style: text.labelLarge?.copyWith(
              color: i == places.length - 1 ? cs.primary : cs.onSurface,
            ),
          ),
        ],
      ],
    );
  }
}
