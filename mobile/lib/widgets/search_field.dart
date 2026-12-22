import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';

/// The search box above a list: Material 3's search bar with a button that clears it. [onChanged] gets what was typed,
/// '' once cleared.
class SearchField extends StatefulWidget {
  const SearchField({super.key, required this.hint, required this.onChanged});

  final String hint;
  final ValueChanged<String> onChanged;

  @override
  State<SearchField> createState() => _SearchFieldState();
}

class _SearchFieldState extends State<SearchField> {
  final _text = TextEditingController();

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
        elevation: const WidgetStatePropertyAll(0),
        textInputAction: TextInputAction.search,
        leading: const Icon(Icons.search),
        onChanged: widget.onChanged,
        trailing: [
          if (_text.text.isNotEmpty)
            IconButton(
              tooltip: 'Clear search',
              onPressed: _clear,
              icon: const Icon(Icons.close),
            ),
        ],
      ),
    ),
  );
}
