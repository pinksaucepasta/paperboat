import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';

/// The magnifier of a search box: 20 from the edge, in the hint's colour, 12 before the text.
class SearchIcon extends StatelessWidget {
  const SearchIcon({super.key});

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.only(left: 20, right: Space.x3),
    child: Icon(
      Icons.search,
      size: 20,
      color: Theme.of(context).colorScheme.onSurfaceVariant,
    ),
  );
}

/// The search box above a list: Material 3's search bar with a button that clears it. [onChanged] gets what was typed,
/// '' once cleared.
class SearchField extends StatefulWidget {
  const SearchField({
    super.key,
    required this.hint,
    required this.onChanged,
    this.initial = '',
  });

  final String hint;

  /// What the list is already narrowed by, when the box comes back to it.
  final String initial;
  final ValueChanged<String> onChanged;

  @override
  State<SearchField> createState() => _SearchFieldState();
}

class _SearchFieldState extends State<SearchField> {
  late final _text = TextEditingController(text: widget.initial);

  @override
  void dispose() {
    _text.dispose();
    super.dispose();
  }

  void _clear() {
    _text.clear();
    widget.onChanged('');
  }

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, Space.x1),
    child: ListenableBuilder(
      listenable: _text,
      builder: (context, _) => SearchBar(
        controller: _text,
        hintText: widget.hint,
        textInputAction: TextInputAction.search,
        leading: const SearchIcon(),
        onChanged: widget.onChanged,
        trailing: [
          if (_text.text.isEmpty)
            const SizedBox(width: 20)
          else
            // The 48 target around a 20 icon: 6 more puts the X 20 from the edge.
            Padding(
              padding: const EdgeInsets.only(right: 6),
              child: IconButton(
                tooltip: 'Clear search',
                onPressed: _clear,
                icon: const Icon(Icons.close, size: 20),
              ),
            ),
        ],
      ),
    ),
  );
}
