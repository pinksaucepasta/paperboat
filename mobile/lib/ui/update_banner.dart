import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';

/// Under the search bar while the server refuses this app version, as Mullvad keeps an unsupported-version notice up
/// (VersionNotificationUseCase.kt): every call fails until the app is updated, so it is said once for all of them.
class UpdateBanner extends StatelessWidget {
  const UpdateBanner({super.key});

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Semantics(
      liveRegion: true,
      container: true,
      child: Container(
        width: double.infinity,
        color: cs.errorContainer,
        padding: const EdgeInsets.symmetric(
          horizontal: Space.x4,
          vertical: Space.x2,
        ),
        child: Row(
          children: [
            Icon(Icons.system_update, size: 18, color: cs.onErrorContainer),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Text(
                'This version of Paperboat is no longer supported. Update the app.',
                style: Theme.of(context).textTheme.bodySmall
                    ?.copyWith(color: cs.onErrorContainer),
              ),
            ),
          ],
        ),
      ),
    );
  }
}
