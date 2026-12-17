import 'package:material_ui/material_ui.dart';

import '../../state/errors.dart';
import '../../theme/app_theme.dart';
import '../../theme/space.dart';
import '../../widgets/copy.dart';

/// The web links found on the terminal's screen and in its scrollback, newest first (ConnectBot's URL scan,
/// ui/components/UrlScanDialog.kt): tap one to open it, or copy it.
Future<void> showTerminalLinks(
  BuildContext context,
  List<String> links,
  Future<void> Function(String url) open,
) => showModalBottomSheet<void>(
  context: context,
  isScrollControlled: true,
  showDragHandle: true,
  builder: (sheet) => _LinksSheet(links: links, open: open),
);

class _LinksSheet extends StatelessWidget {
  const _LinksSheet({required this.links, required this.open});

  final List<String> links;
  final Future<void> Function(String url) open;

  Future<void> _open(BuildContext context, String url) async {
    try {
      await open(url);
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final text = Theme.of(context).textTheme;
    return ConstrainedBox(
      constraints: BoxConstraints(
        maxHeight: MediaQuery.sizeOf(context).height * 0.6,
      ),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x2),
            child: Semantics(
              header: true,
              child: Text('Links on screen', style: text.titleMedium),
            ),
          ),
          if (links.isEmpty)
            Padding(
              padding: const EdgeInsets.all(Space.x4),
              child: Text(
                'No web links in this terminal. Links that start with http:// or https:// show up here.',
                style: text.bodyMedium,
              ),
            )
          else
            Flexible(
              child: ListView.builder(
                shrinkWrap: true,
                itemCount: links.length,
                itemBuilder: (context, i) => ListTile(
                  title: Text(
                    links[i],
                    maxLines: 3,
                    overflow: TextOverflow.ellipsis,
                    style: AppText.mono(size: 13),
                  ),
                  onTap: () => _open(context, links[i]),
                  trailing: IconButton(
                    tooltip: 'Copy link',
                    icon: const Icon(Icons.content_copy, size: 20),
                    onPressed: () => copyText(context, links[i], 'link'),
                  ),
                ),
              ),
            ),
          const SafeArea(top: false, child: SizedBox(height: Space.x2)),
        ],
      ),
    );
  }
}
