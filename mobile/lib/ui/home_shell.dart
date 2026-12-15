import 'package:material_ui/material_ui.dart';

import '../state/app_models.dart';
import '../theme/motion.dart';
import '../theme/space.dart';
import '../widgets/states.dart';
import 'files/choose_machine_sheet.dart';
import 'files/files_screen.dart';
import 'machines_screen.dart';
import 'settings_screen.dart';

/// The one main screen, as in Tailscale's Android app: the machine list with the VPN switch at its head. The
/// account menu opens Settings and an icon with a count opens Files; there is no tab bar.
class HomeShell extends StatefulWidget {
  const HomeShell({super.key});

  @override
  State<HomeShell> createState() => _HomeShellState();
}

class _HomeShellState extends State<HomeShell> {
  bool _prompting = false;
  late final AppModels _models;

  @override
  void initState() {
    super.initState();
    _models = AppScope.read(context);
    _models.files.addListener(_files);
    WidgetsBinding.instance.addPostFrameCallback((_) => _files());
  }

  @override
  void dispose() {
    _models.files.removeListener(_files);
    super.dispose();
  }

  /// Files shared into the app: open Files and ask which machine gets them.
  Future<void> _files() async {
    final files = _models.files;
    if (!mounted || _prompting || files.incoming.isEmpty) return;
    _prompting = true;
    final incoming = files.takeIncoming();
    _openFiles();
    await chooseMachineAndSend(context, incoming);
    _prompting = false;
  }

  void _openFiles() => Navigator.of(context).push(
    MaterialPageRoute<void>(
      builder: (_) => Scaffold(
        appBar: AppBar(title: const Text('Files')),
        body: const FilesScreen(),
      ),
    ),
  );

  void _openSettings() => Navigator.of(context).push(
    MaterialPageRoute<void>(
      builder: (_) => Scaffold(
        appBar: AppBar(title: const Text('Settings')),
        body: const SettingsScreen(),
      ),
    ),
  );

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return Scaffold(
      appBar: AppBar(
        title: const Text('Machines'),
        actions: [
          ListenableBuilder(
            listenable: models.files,
            builder: (context, _) {
              final waiting = models.files.inbox.length;
              return IconButton(
                tooltip: 'Files',
                onPressed: _openFiles,
                icon: Badge(
                  isLabelVisible: waiting > 0,
                  label: Text('$waiting'),
                  child: const Icon(Icons.folder_outlined),
                ),
              );
            },
          ),
          ListenableBuilder(
            listenable: models.session,
            builder: (context, _) {
              final who = models.session.account?.displayName.isNotEmpty == true
                  ? models.session.account!.displayName
                  : (models.session.account?.email ?? '');
              return IconButton(
                tooltip: 'Account and settings',
                onPressed: _openSettings,
                icon: CircleAvatar(
                  radius: 14,
                  child: Text(
                    who.isEmpty
                        ? '?'
                        : String.fromCharCode(who.runes.first).toUpperCase(),
                  ),
                ),
              );
            },
          ),
          const SizedBox(width: Space.x2),
        ],
      ),
      body: ListenableBuilder(
        listenable: models.session,
        builder: (context, _) => Column(
          children: [
            AnimatedSize(
              duration: Motion.of(context, Motion.short4),
              child: models.session.online
                  ? const SizedBox(width: double.infinity)
                  : const OfflineBanner(),
            ),
            const Expanded(
              child: Center(
                child: ConstrainedBox(
                  constraints: BoxConstraints(maxWidth: 720),
                  child: MachinesScreen(),
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}
