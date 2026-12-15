import 'package:material_ui/material_ui.dart';

import '../../theme/icons.dart';
import '../../theme/tokens.dart';

/// The glyph for a file by its extension; a plain page when unknown.
IconData fileGlyph(String name) {
  final dot = name.lastIndexOf('.');
  final ext = dot < 0 ? '' : name.substring(dot + 1).toLowerCase();
  return switch (ext) {
    'pdf' => PhIcons.filePdf,
    'zip' || 'gz' || 'tgz' || 'tar' || '7z' || 'rar' || 'xz' => PhIcons.fileZip,
    'txt' ||
    'md' ||
    'log' ||
    'csv' ||
    'json' ||
    'yaml' ||
    'yml' ||
    'toml' => PhIcons.fileText,
    'jpg' ||
    'jpeg' ||
    'png' ||
    'gif' ||
    'webp' ||
    'heic' ||
    'svg' => PhIcons.image,
    _ => PhIcons.file,
  };
}

/// A rounded tile holding [fileGlyph], the leading mark of a file row.
class FileTile extends StatelessWidget {
  const FileTile({super.key, required this.name});

  final String name;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    return ExcludeSemantics(
      child: Container(
        width: 40,
        height: 40,
        decoration: BoxDecoration(
          color: t.surface,
          borderRadius: BorderRadius.circular(Radii.md),
        ),
        child: Icon(fileGlyph(name), size: 22, color: t.mutedForeground),
      ),
    );
  }
}
