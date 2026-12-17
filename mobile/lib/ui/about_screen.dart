import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/nav_row.dart';
import '../widgets/section_header.dart';

/// About: what is installed (version, revision, server, device) with one button that copies it for support, the
/// privacy policy, and the open-source licences (Tailscale AboutView.kt:83-103, NetBird AboutFragment.java).
class AboutScreen extends StatefulWidget {
  const AboutScreen({super.key});

  @override
  State<AboutScreen> createState() => _AboutScreenState();
}

class _AboutScreenState extends State<AboutScreen> {
  AboutInfo? _about;
  String? _failed;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() async {
    final core = AppScope.read(context).core;
    try {
      final about = await core.aboutInfo();
      if (mounted) {
        setState(() {
          _about = about;
          _failed = null;
        });
      }
    } catch (e) {
      if (mounted) setState(() => _failed = errorText(e));
    }
  }

  Future<void> _openPolicy(String url) async {
    try {
      await AppScope.of(context).core.openBrowser(url);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  /// One block support can read: what is installed, nothing about the person.
  String _details(AppInfo? info) => [
    if (info != null) 'Paperboat ${info.version} (${info.build})',
    if (_about != null && _about!.commit.isNotEmpty)
      'Revision ${_about!.commit}',
    if (info != null && info.deviceName.isNotEmpty) 'Device ${info.deviceName}',
    if (info != null && info.serverUrl.isNotEmpty) 'Server ${info.serverUrl}',
  ].join('\n');

  Widget _policyRow() {
    final about = _about;
    if (_failed != null || about == null) {
      return NavRow(
        icon: Icons.privacy_tip_outlined,
        title: 'Privacy policy',
        subtitle: _failed ?? 'Loading…',
        onTap: _failed == null ? null : _load,
      );
    }
    if (about.privacyUrl.isEmpty) {
      return NavRow(
        icon: Icons.privacy_tip_outlined,
        title: 'Privacy policy',
        subtitle: about.privacyError ?? 'This server publishes no privacy policy address. Ask whoever runs it.',
        onTap: about.privacyError == null ? null : _load,
      );
    }
    return NavRow(
      icon: Icons.privacy_tip_outlined,
      title: 'Privacy policy',
      subtitle: Uri.tryParse(about.privacyUrl)?.host,
      external: true,
      onTap: () => _openPolicy(about.privacyUrl),
    );
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return Scaffold(
      appBar: AppBar(title: const Text('About Paperboat')),
      body: FocusTraversalGroup(
        child: ListenableBuilder(
          listenable: models.session,
          builder: (context, _) {
            final info = models.session.appInfo;
            return ListView(
              padding: const EdgeInsets.only(bottom: Space.x8),
              children: [
                const SectionHeader('This app'),
                if (info != null)
                  CopyRow(
                    label: 'Version',
                    value: '${info.version} (${info.build})',
                  ),
                if (_about != null && _about!.commit.isNotEmpty)
                  CopyRow(label: 'Revision', value: _about!.commit),
                if (info != null && info.serverUrl.isNotEmpty)
                  CopyRow(label: 'Server', value: info.serverUrl),
                Padding(
                  padding: const EdgeInsets.fromLTRB(
                    Space.x4,
                    Space.x2,
                    Space.x4,
                    0,
                  ),
                  child: Align(
                    alignment: Alignment.centerLeft,
                    child: FilledButton.tonalIcon(
                      onPressed: () =>
                          copyText(context, _details(info), 'app details'),
                      icon: const Icon(Icons.content_copy, size: 18),
                      label: const Text('Copy app details'),
                    ),
                  ),
                ),
                const SectionHeader('Legal'),
                _policyRow(),
                NavRow(
                  icon: Icons.description_outlined,
                  title: 'Open-source licences',
                  subtitle: 'The libraries Paperboat is built with',
                  onTap: () => showLicensePage(
                    context: context,
                    applicationName: 'Paperboat',
                    applicationVersion: info?.version,
                  ),
                ),
              ],
            );
          },
        ),
      ),
    );
  }
}
