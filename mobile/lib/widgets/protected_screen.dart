import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/core.dart';
import '../state/app_models.dart';

/// Keeps what [child] shows out of screenshots and the recents list while it
/// is on screen (`screen.protect`, as Mullvad's SecureScreenWhileInView).
class ProtectedScreen extends StatefulWidget {
  const ProtectedScreen({super.key, required this.level, required this.child});

  final ScreenProtection level;
  final Widget child;

  @override
  State<ProtectedScreen> createState() => _ProtectedScreenState();
}

class _ProtectedScreenState extends State<ProtectedScreen> {
  late final Core _core;
  late final String _key = 'screen-${identityHashCode(this)}';

  @override
  void initState() {
    super.initState();
    _core = AppScope.read(context).core;
    _set(widget.level);
  }

  @override
  void didUpdateWidget(ProtectedScreen old) {
    super.didUpdateWidget(old);
    if (old.level != widget.level) _set(widget.level);
  }

  @override
  void dispose() {
    _set(ScreenProtection.off);
    super.dispose();
  }

  // Nothing to tell the user when Android refuses: the screen works the same.
  void _set(ScreenProtection level) =>
      unawaited(_core.protectScreen(_key, level).catchError((Object _) {}));

  @override
  Widget build(BuildContext context) => widget.child;
}
