import 'package:material_ui/material_ui.dart';
import 'package:paperboat/widgets/brand_mark.dart';

/// The launcher icon as the system draws it, for the screenshots: the brand gradient top to bottom behind the boat on
/// the adaptive 108dp canvas (boat 48dp wide, centred, as in ic_launcher_foreground.xml), cut by the three masks launchers
/// use. The boat is flat white here (the drawable fades it to #eaf0ff); test/app_icon_test.dart ties the gradient to the
/// drawable and to the brand CSS.
const iconGradient = LinearGradient(
  begin: Alignment.topCenter,
  end: Alignment.bottomCenter,
  colors: [Color(0xFF4275F8), Color(0xFF1D52EB), Color(0xFF0F3DD8)],
  stops: [0, 0.55, 1],
);

class IconTile extends StatelessWidget {
  const IconTile({super.key, required this.size, required this.radius});

  final double size;

  /// Corner radius as a share of [size]: 0.5 is a circle.
  final double radius;

  @override
  Widget build(BuildContext context) {
    return ClipRRect(
      borderRadius: BorderRadius.circular(size * radius),
      child: SizedBox.square(
        dimension: size,
        child: DecoratedBox(
          decoration: const BoxDecoration(gradient: iconGradient),
          child: Center(
            child: BrandMark(height: size * 28.8 / 108, color: Colors.white),
          ),
        ),
      ),
    );
  }
}

/// A mono tile, as Android 13 themed icons draw it: the boat in the theme's colour on its container.
class ThemedIconTile extends StatelessWidget {
  const ThemedIconTile({super.key, required this.size});

  final double size;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return ClipOval(
      child: SizedBox.square(
        dimension: size,
        child: ColoredBox(
          color: cs.primaryContainer,
          child: Center(
            child: BrandMark(
              height: size * 28.8 / 108,
              color: cs.onPrimaryContainer,
            ),
          ),
        ),
      ),
    );
  }
}

/// The icon at launcher size (48dp), at the adaptive canvas (108dp) in each mask, and as a themed icon.
class IconSheet extends StatelessWidget {
  const IconSheet({super.key});

  @override
  Widget build(BuildContext context) {
    final text = Theme.of(context).textTheme;
    Widget labelled(String label, Widget child) => Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        child,
        const SizedBox(height: 8),
        Text(label, style: text.bodySmall),
      ],
    );
    return Scaffold(
      body: SafeArea(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text('App icon', style: text.headlineMedium),
              const SizedBox(height: 24),
              Wrap(
                spacing: 24,
                runSpacing: 24,
                children: [
                  labelled('Circle', const IconTile(size: 108, radius: 0.5)),
                  labelled('Squircle', const IconTile(size: 108, radius: 0.32)),
                  labelled(
                    'Rounded square',
                    const IconTile(size: 108, radius: 0.18),
                  ),
                  labelled(
                    'Themed (Android 13)',
                    const ThemedIconTile(size: 108),
                  ),
                ],
              ),
              const SizedBox(height: 32),
              Text('Launcher size, 48dp', style: text.titleMedium),
              const SizedBox(height: 12),
              const Row(
                children: [
                  IconTile(size: 48, radius: 0.5),
                  SizedBox(width: 16),
                  IconTile(size: 48, radius: 0.32),
                  SizedBox(width: 16),
                  IconTile(size: 48, radius: 0.18),
                  SizedBox(width: 16),
                  ThemedIconTile(size: 48),
                ],
              ),
            ],
          ),
        ),
      ),
    );
  }
}
