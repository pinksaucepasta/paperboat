import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';

import '../theme/tokens.dart';
import 'brand_mark.dart';

/// The full-screen brand blue of the console's sign-in screens, in both themes.
class BrandScreen extends StatelessWidget {
  const BrandScreen({super.key, required this.child});

  final Widget child;

  @override
  Widget build(BuildContext context) {
    return AnnotatedRegion<SystemUiOverlayStyle>(
      value: SystemUiOverlayStyle.light,
      child: Scaffold(
        backgroundColor: Tokens.brandTo,
        body: DecoratedBox(
          decoration: const BoxDecoration(
            gradient: LinearGradient(
              begin: Alignment.topCenter,
              end: Alignment.bottomCenter,
              colors: [Tokens.brandFrom, Tokens.brand, Tokens.brandTo],
              stops: [0, 0.55, 1],
            ),
          ),
          child: SafeArea(
            child: FocusTraversalGroup(
              child: Center(
                child: SingleChildScrollView(
                  padding: const EdgeInsets.all(Space.x6),
                  child: ConstrainedBox(
                    constraints: const BoxConstraints(maxWidth: 480),
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        const BrandLockup(size: 24, reversed: true),
                        const SizedBox(height: Space.x8),
                        child,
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

/// Buttons on the brand blue: white for the main action, a white wash for the other.
abstract final class OnBrand {
  static final _ring = WidgetStateProperty.resolveWith<BorderSide?>(
    (states) => states.contains(WidgetState.focused)
        ? const BorderSide(color: Colors.white, width: 3)
        : null,
  );

  static ButtonStyle get primary => FilledButton.styleFrom(
    backgroundColor: Colors.white,
    foregroundColor: Tokens.brandTo,
  ).copyWith(side: _ring);

  static ButtonStyle get secondary => FilledButton.styleFrom(
    backgroundColor: Colors.white.withValues(alpha: 0.15),
    foregroundColor: Colors.white,
  ).copyWith(side: _ring);
}
