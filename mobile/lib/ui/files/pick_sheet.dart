import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../state/files_model.dart';
import '../../theme/space.dart';
import '../../widgets/sheets.dart';
import 'file_icon.dart';

/// Asks what to send or share: files, which are taken as they are picked, or folders. Android picks one folder at a time,
/// so a folder waits here for others, and for files, until [action]. Empty when the person backs out.
Future<List<LocalFile>> pickFiles(
  BuildContext context, {
  String action = 'Send',
}) async =>
    await showSheet<List<LocalFile>>(
      context,
      builder: (_) =>
          _PickSheet(files: AppScope.of(context).files, action: action),
    ) ??
    const [];

class _PickSheet extends StatefulWidget {
  const _PickSheet({required this.files, required this.action});

  final FilesModel files;
  final String action;

  @override
  State<_PickSheet> createState() => _PickSheetState();
}

class _PickSheetState extends State<_PickSheet> {
  List<LocalFile> _picked = const [];
  String? _error;

  Future<void> _pick(String source) async {
    try {
      final more = await widget.files.pick(source);
      if (!mounted || more.isEmpty) return;
      if (_picked.isEmpty && source == 'files') {
        Navigator.of(context).pop(more);
        return;
      }
      setState(() {
        _picked = [..._picked, ...more];
        _error = null;
      });
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) => SafeArea(
    child: Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Flexible(
          child: ListView(
            shrinkWrap: true,
            children: [
              for (final f in _picked)
                ListTile(
                  leading: FileTile(name: f.name, folder: f.folder),
                  title: Text(
                    f.name,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                  ),
                  trailing: IconButton(
                    tooltip: 'Remove ${f.name}',
                    onPressed: () => setState(
                      () => _picked = [
                        for (final other in _picked)
                          if (!identical(other, f)) other,
                      ],
                    ),
                    icon: const Icon(Icons.close),
                  ),
                ),
              ListTile(
                leading: const Icon(Icons.insert_drive_file_outlined),
                title: Text(_picked.isEmpty ? 'Choose files' : 'Add files'),
                onTap: () => _pick('files'),
              ),
              ListTile(
                leading: const Icon(Icons.folder_outlined),
                title: Text(
                  _picked.isEmpty ? 'Choose a folder' : 'Add a folder',
                ),
                onTap: () => _pick('folder'),
              ),
              if (_error != null)
                ListTile(
                  title: Text(
                    _error!,
                    style: TextStyle(
                      color: Theme.of(context).colorScheme.error,
                    ),
                  ),
                ),
            ],
          ),
        ),
        if (_picked.isNotEmpty)
          Padding(
            padding: const EdgeInsets.all(Space.x4),
            child: FilledButton(
              onPressed: () => Navigator.of(context).pop(_picked),
              child: Text('${widget.action} ${countPicked(_picked)}'),
            ),
          ),
      ],
    ),
  );
}
