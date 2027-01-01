import 'package:animations/animations.dart';
import 'package:material_ui/material_ui.dart';

import '../theme/motion.dart';

/// Swaps one whole screen for another (starting, sign-in, Home) the Material way: the old one fades out, then the new
/// one fades in, on the app's own ground so the two are never on screen together. Give each screen its own [child]
/// key.
class ScreenSwitcher extends StatelessWidget {
  const ScreenSwitcher({super.key, required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context) {
    return PageTransitionSwitcher(
      duration: Motion.of(context, Motion.medium2),
      transitionBuilder: (child, primary, secondary) => FadeThroughTransition(
        animation: primary,
        secondaryAnimation: secondary,
        fillColor: Theme.of(context).colorScheme.surface,
        child: child,
      ),
      child: child,
    );
  }
}
