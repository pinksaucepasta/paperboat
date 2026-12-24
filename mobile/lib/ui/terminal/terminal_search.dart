import 'package:material_ui/material_ui.dart';

import '../../theme/space.dart';

/// What the view found: how many matches, and which one is marked, counted from the newest (-1: none).
typedef TerminalMatches = ({int total, int index});

/// The slim search field over the terminal, above the keyboard. [search] marks a match and scrolls to it: with a
/// step of 0 the newest, 1 the next older and -1 the next newer one.
class TerminalSearchBar extends StatefulWidget {
  const TerminalSearchBar({
    super.key,
    required this.search,
    required this.onClose,
  });

  final Future<TerminalMatches> Function(String text, int step) search;
  final VoidCallback onClose;

  @override
  State<TerminalSearchBar> createState() => _TerminalSearchBarState();
}

class _TerminalSearchBarState extends State<TerminalSearchBar> {
  String _text = '';
  TerminalMatches _found = (total: 0, index: -1);

  Future<void> _find(String text, int step) async {
    _text = text;
    final found = await widget.search(text, step);
    if (mounted && text == _text) setState(() => _found = found);
  }

  String get _count {
    if (_text.isEmpty) return '';
    if (_found.total == 0) return 'No matches';
    return '${_found.index + 1} of ${_found.total}';
  }

  @override
  Widget build(BuildContext context) {
    final any = _found.total > 0;
    return Material(
      elevation: 2,
      child: Padding(
        padding: const EdgeInsets.only(left: Space.md),
        child: Row(
          children: [
            Expanded(
              child: TextField(
                autofocus: true,
                autocorrect: false,
                enableSuggestions: false,
                textInputAction: TextInputAction.search,
                decoration: const InputDecoration(
                  hintText: 'Search',
                  border: InputBorder.none,
                  isDense: true,
                ),
                onChanged: (text) => _find(text, 0),
                // Enter goes to the next older match and keeps the field.
                onEditingComplete: () => _find(_text, 1),
              ),
            ),
            Text(_count, style: Theme.of(context).textTheme.bodySmall),
            IconButton(
              tooltip: 'Previous match',
              onPressed: any ? () => _find(_text, 1) : null,
              icon: const Icon(Icons.keyboard_arrow_up),
            ),
            IconButton(
              tooltip: 'Next match',
              onPressed: any ? () => _find(_text, -1) : null,
              icon: const Icon(Icons.keyboard_arrow_down),
            ),
            IconButton(
              tooltip: 'Close search',
              onPressed: widget.onClose,
              icon: const Icon(Icons.close),
            ),
          ],
        ),
      ),
    );
  }
}
