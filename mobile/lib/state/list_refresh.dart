import 'package:flutter/foundation.dart';

/// Tells the lists that were opened to read their first page again, quietly (the rows stay while it runs): when the
/// app comes back to the front, or a page is chosen again. [kinds] names which lists ('terminals', 'previews',
/// 'tunnels'); null means all of them. The core's `data.changed` event (the server's account long poll) calls it too.
class ListRefresh extends ChangeNotifier {
  Set<String>? kinds;

  void refresh([Set<String>? what]) {
    kinds = what;
    notifyListeners();
  }

  /// True when a list of [kind] should read again for the last [refresh].
  bool covers(String kind) => kinds == null || kinds!.contains(kind);
}
