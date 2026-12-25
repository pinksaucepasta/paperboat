import 'dart:async';
import 'dart:typed_data';

import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/composer_model.dart';
import '../../state/errors.dart';
import '../../theme/space.dart';
import '../../widgets/copy.dart';
import '../../widgets/sheets.dart';

/// The box for a long prompt, over the terminal above the keyboard: text as in any text field, pictures and files,
/// and Send. The files go to the machine first; then the text with their paths is pasted in one piece.
class TerminalComposer extends StatefulWidget {
  const TerminalComposer({
    super.key,
    required this.draftKey,
    required this.machine,
    required this.attached,
    required this.submit,
    required this.onClose,
  });

  /// The terminal session the draft belongs to.
  final String draftKey;
  final Machine machine;
  final bool attached;

  /// Pastes into the terminal, then Enter when asked.
  final Future<void> Function(String text, bool enter) submit;
  final VoidCallback onClose;

  @override
  State<TerminalComposer> createState() => _TerminalComposerState();
}

class _TerminalComposerState extends State<TerminalComposer> {
  late final AppModels _models = AppScope.read(context);
  late final ComposerModel _composer = _models.composer;
  late final TextEditingController _text = TextEditingController(
    text: _composer.draft(widget.draftKey).text,
  );
  bool _delivering = false;

  @override
  void initState() {
    super.initState();
    _composer.addListener(_changed);
  }

  @override
  void dispose() {
    // A send that is waiting does not fire later, out of sight.
    _composer.draft(widget.draftKey).wantsEnter = null;
    _composer.removeListener(_changed);
    _text.dispose();
    super.dispose();
  }

  @override
  void didUpdateWidget(TerminalComposer old) {
    super.didUpdateWidget(old);
    if (widget.attached && !old.attached) _deliver();
  }

  void _changed() {
    if (!mounted) return;
    setState(() {});
    _deliver();
  }

  Future<void> _deliver() async {
    final d = _composer.draft(widget.draftKey);
    final enter = d.wantsEnter;
    final paths = d.paths;
    if (_delivering || !widget.attached || enter == null || paths == null) {
      return;
    }
    _delivering = true;
    try {
      await widget.submit(composedText(d.text, paths), enter);
      _composer.sent(widget.draftKey);
      if (mounted) widget.onClose();
    } on FormatException {
      _composer.failed(
        widget.draftKey,
        'A file got a name on the machine that cannot be typed safely. Rename it and attach it again.',
      );
    } catch (e) {
      _composer.failed(widget.draftKey, errorText(e));
    } finally {
      _delivering = false;
    }
  }

  void _send({required bool enter}) =>
      _composer.upload(widget.draftKey, widget.machine, enter: enter);

  Future<void> _attach(String source) async {
    try {
      final picked = await _models.core.filesPick(source);
      if (!_composer.add(widget.draftKey, picked) && mounted) {
        showMessage(context, 'At most $maxComposerFiles files at once.');
      }
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  String _status(ComposerDraft d) {
    if (d.error != null) return d.error!;
    if (!widget.attached) return 'Send waits for the terminal to reconnect.';
    if (!d.uploading) return '';
    final n = d.files.length;
    final what = countPicked(d.files);
    final percent = ((d.progress ?? 0) * 100).round();
    return d.wantsEnter == null
        ? 'Uploading $what, $percent%'
        : 'Sends once $what ${n == 1 ? 'is' : 'are'} uploaded, $percent%';
  }

  @override
  Widget build(BuildContext context) {
    final d = _composer.draft(widget.draftKey);
    final theme = Theme.of(context);
    final ready = widget.attached && !d.empty && !d.uploading;
    final low = MediaQuery.sizeOf(context).height < 480;
    final status = _status(d);
    return Material(
      elevation: 3,
      color: theme.colorScheme.surface,
      shape: Border(top: BorderSide(color: theme.colorScheme.outlineVariant)),
      child: Padding(
        padding: const EdgeInsets.fromLTRB(Space.x2, Space.x1, Space.x2, 0),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            if (d.files.isNotEmpty)
              SizedBox(
                height: 64,
                child: ListView(
                  scrollDirection: Axis.horizontal,
                  children: [
                    for (final f in d.files)
                      _Attachment(
                        file: f,
                        thumbnail: d.thumbnails.putIfAbsent(
                          f.uri,
                          () => _models.core
                              .filesThumbnail(f.uri)
                              .catchError((Object _) => null),
                        ),
                        progress: d.uploading ? d.progress ?? 0 : null,
                        failed: d.error != null,
                        onRemove: () => _composer.remove(widget.draftKey, f),
                      ),
                  ],
                ),
              ),
            TextField(
              controller: _text,
              autofocus: true,
              minLines: 1,
              maxLines: low ? 2 : 5,
              maxLength: maxComposerChars,
              textCapitalization: TextCapitalization.sentences,
              keyboardType: TextInputType.multiline,
              decoration: const InputDecoration(
                hintText: 'Write a prompt',
                border: InputBorder.none,
                isDense: true,
                counterText: '',
              ),
              onChanged: (text) => _composer.setText(widget.draftKey, text),
            ),
            if (status.isNotEmpty)
              Row(
                children: [
                  Expanded(
                    child: Text(
                      status,
                      style: theme.textTheme.bodySmall?.copyWith(
                        color: d.error != null ? theme.colorScheme.error : null,
                      ),
                    ),
                  ),
                  if (d.error != null && d.files.isNotEmpty)
                    TextButton(
                      onPressed: widget.attached
                          ? () => _send(enter: true)
                          : null,
                      child: const Text('Try again'),
                    ),
                ],
              ),
            Row(
              children: [
                PopupMenuButton<String>(
                  tooltip: 'Add a picture',
                  icon: const Icon(Icons.add_photo_alternate_outlined),
                  iconColor: theme.colorScheme.onSurfaceVariant,
                  onSelected: (source) => unawaited(_attach(source)),
                  itemBuilder: (context) => const [
                    PopupMenuItem(value: 'camera', child: Text('Take a photo')),
                    PopupMenuItem(
                      value: 'photos',
                      child: Text('Choose photos'),
                    ),
                  ],
                ),
                PopupMenuButton<String>(
                  tooltip: 'Add a file or folder',
                  icon: const Icon(Icons.attach_file),
                  iconColor: theme.colorScheme.onSurfaceVariant,
                  onSelected: (source) => unawaited(_attach(source)),
                  itemBuilder: (context) => const [
                    PopupMenuItem(value: 'files', child: Text('Choose files')),
                    PopupMenuItem(
                      value: 'folder',
                      child: Text('Choose a folder'),
                    ),
                  ],
                ),
                const Spacer(),
                IconButton(
                  tooltip: 'Close the composer',
                  onPressed: widget.onClose,
                  icon: const Icon(Icons.keyboard_arrow_down),
                ),
                FilledButton(
                  onPressed: ready ? () => _send(enter: true) : null,
                  onLongPress: ready ? () => _sendMenu(context) : null,
                  child: const Text('Send'),
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }

  Future<void> _sendMenu(BuildContext context) async {
    final enter = await showSheet<bool>(
      context,
      builder: (context) => SafeArea(
        child: ListTile(
          title: const Text('Paste without Enter'),
          onTap: () => Navigator.of(context).pop(false),
        ),
      ),
    );
    if (enter != null && mounted) _send(enter: enter);
  }
}

class _Attachment extends StatelessWidget {
  const _Attachment({
    required this.file,
    required this.thumbnail,
    required this.progress,
    required this.failed,
    required this.onRemove,
  });

  final LocalFile file;
  final Future<Uint8List?> thumbnail;
  final double? progress;
  final bool failed;
  final VoidCallback onRemove;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Padding(
      padding: const EdgeInsets.only(right: Space.x2),
      child: SizedBox.square(
        dimension: 64,
        child: Stack(
          fit: StackFit.expand,
          children: [
            ClipRRect(
              borderRadius: BorderRadius.circular(8),
              child: ColoredBox(
                color: cs.surfaceContainerHighest,
                child: FutureBuilder(
                  future: thumbnail,
                  builder: (context, snapshot) => snapshot.data != null
                      ? Image.memory(
                          snapshot.data!,
                          fit: BoxFit.cover,
                          semanticLabel: file.name,
                        )
                      : Padding(
                          padding: const EdgeInsets.all(Space.x1),
                          child: Center(
                            child: Text(
                              file.name,
                              maxLines: 2,
                              overflow: TextOverflow.ellipsis,
                              style: Theme.of(context).textTheme.labelSmall,
                            ),
                          ),
                        ),
                ),
              ),
            ),
            if (progress != null)
              Center(child: CircularProgressIndicator(value: progress)),
            if (failed) Center(child: Icon(Icons.error, color: cs.error)),
            Positioned(
              top: 0,
              right: 0,
              child: IconButton.filledTonal(
                tooltip: 'Remove ${file.name}',
                iconSize: 14,
                padding: EdgeInsets.zero,
                constraints: const BoxConstraints.tightFor(
                  width: 24,
                  height: 24,
                ),
                style: IconButton.styleFrom(
                  tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                ),
                onPressed: onRemove,
                icon: const Icon(Icons.close),
              ),
            ),
          ],
        ),
      ),
    );
  }
}
