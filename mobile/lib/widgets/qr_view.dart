import 'package:material_ui/material_ui.dart';
import 'package:qr/qr.dart';

/// A QR code of [data]: black modules on white with the four-module quiet zone the standard asks for, in every
/// theme, so a phone's camera reads it from a TV screen too (Tailscale shows the sign-in address as a QR, LoginQRView.kt).
class QrView extends StatelessWidget {
  const QrView({
    super.key,
    required this.data,
    this.size = 200,
    this.label = 'QR code',
  });

  final String data;
  final double size;

  /// What a screen reader says about the picture.
  final String label;

  @override
  Widget build(BuildContext context) {
    final image = QrImage(
      QrCode.fromData(data: data, errorCorrectLevel: QrErrorCorrectLevel.M),
    );
    return Semantics(
      image: true,
      label: label,
      child: ExcludeSemantics(
        child: SizedBox.square(
          dimension: size,
          child: CustomPaint(painter: _QrPainter(image)),
        ),
      ),
    );
  }
}

class _QrPainter extends CustomPainter {
  _QrPainter(this.image);

  static const _quiet = 4;
  final QrImage image;

  @override
  void paint(Canvas canvas, Size size) {
    final cell = size.width / (image.moduleCount + 2 * _quiet);
    canvas.drawRect(
      Offset.zero & size,
      Paint()..color = const Color(0xFFFFFFFF),
    );
    final dark = Paint()
      ..color = const Color(0xFF000000)
      ..isAntiAlias = false;
    for (var row = 0; row < image.moduleCount; row++) {
      for (var col = 0; col < image.moduleCount; col++) {
        if (image.isDark(row, col)) {
          canvas.drawRect(
            Rect.fromLTWH(
              (col + _quiet) * cell,
              (row + _quiet) * cell,
              cell,
              cell,
            ),
            dark,
          );
        }
      }
    }
  }

  @override
  bool shouldRepaint(_QrPainter old) => old.image != image;
}
