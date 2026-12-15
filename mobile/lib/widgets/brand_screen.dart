import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';
import 'brand_mark.dart';

/// A plain Material screen with the Paperboat lockup above [child]: start-up and start-up failure.
class BrandScreen extends StatelessWidget {
  const BrandScreen({super.key, required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      body: SafeArea(
        child: FocusTraversalGroup(
          child: Center(
            child: SingleChildScrollView(
              padding: const EdgeInsets.all(Space.x6),
              child: ConstrainedBox(
                constraints: const BoxConstraints(maxWidth: 480),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    const BrandLockup(size: 24),
                    const SizedBox(height: Space.x8),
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
