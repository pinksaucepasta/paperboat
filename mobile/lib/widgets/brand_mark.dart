import 'package:material_ui/material_ui.dart';

import '../theme/app_theme.dart';
import '../theme/tokens.dart';

/// The boat on a 10 x 6 grid (brand/src/brand.ts `boatPath`), 60 units per cell.
Path boatPath() {
  // Two outlines: the sail steps, and the hull. Even-odd keeps the notch between them open.
  final sail = Path()
    ..moveTo(270, 0)
    ..lineTo(330, 0)
    ..lineTo(330, 60)
    ..lineTo(390, 60)
    ..lineTo(390, 120)
    ..lineTo(450, 120)
    ..lineTo(450, 180)
    ..lineTo(150, 180)
    ..lineTo(150, 120)
    ..lineTo(210, 120)
    ..lineTo(210, 60)
    ..lineTo(270, 60)
    ..close();
  final hull = Path()
    ..moveTo(0, 180)
    ..lineTo(120, 180)
    ..lineTo(120, 240)
    ..lineTo(480, 240)
    ..lineTo(480, 180)
    ..lineTo(600, 180)
    ..lineTo(600, 240)
    ..lineTo(540, 240)
    ..lineTo(540, 300)
    ..lineTo(480, 300)
    ..lineTo(480, 360)
    ..lineTo(120, 360)
    ..lineTo(120, 300)
    ..lineTo(60, 300)
    ..lineTo(60, 240)
    ..lineTo(0, 240)
    ..close();
  return Path()
    ..addPath(sail, Offset.zero)
    ..addPath(hull, Offset.zero)
    ..fillType = PathFillType.evenOdd;
}

class _MarkPainter extends CustomPainter {
  const _MarkPainter(this.color);

  final Color color;

  @override
  void paint(Canvas canvas, Size size) {
    canvas.scale(size.width / 600, size.height / 360);
    canvas.drawPath(boatPath(), Paint()..color = color);
  }

  @override
  bool shouldRepaint(_MarkPainter old) => old.color != color;
}

/// The Paperboat mark. Heights divisible by 6 keep its cells on whole pixels.
class BrandMark extends StatelessWidget {
  const BrandMark({super.key, this.height = 24, this.color});

  final double height;
  final Color? color;

  @override
  Widget build(BuildContext context) {
    return ExcludeSemantics(
      child: SizedBox(
        width: height * 10 / 6,
        height: height,
        child: CustomPaint(
          painter: _MarkPainter(color ?? Tokens.of(context).foreground),
        ),
      ),
    );
  }
}

/// Mark and lowercase wordmark: font size = mark height, gap = two thirds of it.
class BrandLockup extends StatelessWidget {
  const BrandLockup({super.key, this.size = 18, this.reversed = false});

  final double size;

  /// White on the brand blue: Medium instead of SemiBold.
  final bool reversed;

  @override
  Widget build(BuildContext context) {
    final ink = reversed ? Colors.white : Tokens.of(context).foreground;
    return Semantics(
      label: 'Paperboat',
      excludeSemantics: true,
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          BrandMark(
            height: size,
            color: reversed ? Colors.white : Tokens.brand,
          ),
          SizedBox(width: size * 2 / 3),
          Text(
            'paperboat',
            textScaler: TextScaler.noScaling,
            style: AppText.wordmark(
              size,
              reversed: reversed,
            ).copyWith(color: ink),
          ),
        ],
      ),
    );
  }
}
