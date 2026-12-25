import 'package:material_ui/material_ui.dart';

/// The glyph for a file by its extension; a plain page when unknown.
IconData fileGlyph(String name) {
  final dot = name.lastIndexOf('.');
  final ext = dot < 0 ? '' : name.substring(dot + 1).toLowerCase();
  return switch (ext) {
    'pdf' => Icons.picture_as_pdf_outlined,
    'zip' ||
    'gz' ||
    'tgz' ||
    'tar' ||
    '7z' ||
    'rar' ||
    'xz' => Icons.folder_zip_outlined,
    'txt' ||
    'md' ||
    'log' ||
    'csv' ||
    'json' ||
    'yaml' ||
    'yml' ||
    'toml' => Icons.description_outlined,
    'jpg' ||
    'jpeg' ||
    'png' ||
    'gif' ||
    'webp' ||
    'heic' ||
    'svg' => Icons.image_outlined,
    _ => Icons.insert_drive_file_outlined,
  };
}

/// A rounded tile holding [fileGlyph], the leading mark of a file row.
class FileTile extends StatelessWidget {
  const FileTile({super.key, required this.name, this.folder = false});

  final String name;
  final bool folder;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return ExcludeSemantics(
      child: CircleAvatar(
        backgroundColor: cs.secondaryContainer,
        foregroundColor: cs.onSecondaryContainer,
        child: Icon(folder ? Icons.folder_outlined : fileGlyph(name)),
      ),
    );
  }
}
