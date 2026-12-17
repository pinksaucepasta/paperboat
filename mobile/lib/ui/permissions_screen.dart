import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/nav_row.dart';
import '../widgets/reason_card.dart';

/// What Android lets Paperboat do: notifications, running in the background, always-on VPN. Each row says where it
/// stands and opens Android's own page for it (Pangolin MainActivity.kt:995-1045, ConnectBot SettingsScreen.kt:378-387,
/// Tailscale PermissionsView.kt). The state is read again when the person comes back from Android's settings.
class PermissionsScreen extends StatefulWidget {
  const PermissionsScreen({super.key});

  @override
  State<PermissionsScreen> createState() => _PermissionsScreenState();
}

class _PermissionsScreenState extends State<PermissionsScreen>
    with WidgetsBindingObserver {
  SystemPermissions _state = const SystemPermissions();
  String? _failed;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    unawaited(_load());
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) unawaited(_load());
  }

  Future<void> _load() async {
    final core = AppScope.read(context).core;
    try {
      final state = await core.permissions();
      if (mounted) {
        setState(() {
          _state = state;
          _failed = null;
        });
      }
    } catch (e) {
      if (mounted) setState(() => _failed = errorText(e));
    }
  }

  Future<void> _open(SystemSettingsPage page) async {
    try {
      await AppScope.of(context).core.openSystemSettings(page);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final notifications = _state.notifications;
    final battery = _state.batteryUnrestricted;
    return Scaffold(
      appBar: AppBar(title: const Text('Permissions')),
      body: FocusTraversalGroup(
        child: ListView(
          padding: const EdgeInsets.only(bottom: Space.x8),
          children: [
            Padding(
              padding: const EdgeInsets.all(Space.x4),
              child: Text(
                'Paperboat works best with these allowed. Each row opens Android’s own setting for it.',
                style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
              ),
            ),
            if (_failed != null)
              Padding(
                padding: const EdgeInsets.fromLTRB(
                  Space.x4,
                  0,
                  Space.x4,
                  Space.x2,
                ),
                child: ReasonCard(
                  icon: Icons.info_outline,
                  title: 'Paperboat could not read these settings',
                  fix: _failed,
                  action: TextButton(
                    onPressed: _load,
                    child: const Text('Try again'),
                  ),
                ),
              ),
            NavRow(
              icon: notifications == true
                  ? Icons.notifications_active_outlined
                  : Icons.notifications_off_outlined,
              iconColor: _tone(cs, notifications),
              title: 'Notifications',
              subtitle: switch (notifications) {
                true => 'Allowed',
                false =>
                  'Blocked. The VPN’s status and arriving files are not shown.',
                null => 'Open Android’s notification settings for Paperboat',
              },
              external: true,
              onTap: () => _open(SystemSettingsPage.notifications),
            ),
            NavRow(
              icon: Icons.battery_charging_full_outlined,
              iconColor: _tone(cs, battery),
              title: 'Battery',
              subtitle: switch (battery) {
                true => 'Unrestricted',
                false => 'Optimised. Android may stop the VPN and terminals when the screen is off.',
                null => 'Open Android’s battery settings for Paperboat',
              },
              external: true,
              onTap: () => _open(SystemSettingsPage.battery),
            ),
            NavRow(
              icon: Icons.vpn_lock_outlined,
              title: 'Always-on VPN',
              subtitle: 'Keeps the VPN on across restarts and network changes. Set in Android’s VPN settings.',
              external: true,
              onTap: () => _open(SystemSettingsPage.vpn),
            ),
            NavRow(
              icon: Icons.settings_applications_outlined,
              title: 'All Paperboat permissions',
              subtitle: 'Android’s page for this app',
              external: true,
              onTap: () => _open(SystemSettingsPage.app),
            ),
          ],
        ),
      ),
    );
  }

  /// Green when allowed, amber when Android holds it back, plain when it did not say.
  Color? _tone(ColorScheme cs, bool? allowed) => switch (allowed) {
    true => cs.success,
    false => cs.warning,
    null => null,
  };
}
