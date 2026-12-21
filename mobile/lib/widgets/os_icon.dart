import 'package:flutter_svg/flutter_svg.dart';
import 'package:material_ui/material_ui.dart';

/// The machine's operating system as its mark (Simple Icons, assets/icons), tinted like an [Icon]; a plain computer for
/// an OS the app has no mark for.
class OsIcon extends StatelessWidget {
  const OsIcon(this.platform, {super.key, this.color});

  final String platform;
  final Color? color;

  static String? _asset(String platform) => switch (platform.toLowerCase()) {
    'android' => 'android',
    'darwin' || 'macos' => 'apple',
    'windows' => 'windows',
    'linux' => 'linux',
    _ => null,
  };

  @override
  Widget build(BuildContext context) {
    final asset = _asset(platform);
    if (asset == null) return Icon(Icons.computer_outlined, color: color);
    final icon = IconTheme.of(context);
    final size = icon.size ?? 24;
    return SvgPicture.asset(
      'assets/icons/$asset.svg',
      width: size,
      height: size,
      semanticsLabel: platform,
      colorFilter: ColorFilter.mode(color ?? icon.color!, BlendMode.srcIn),
    );
  }
}
