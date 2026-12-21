import 'package:flutter/foundation.dart';

/// Tells the lists that were opened to read their first page again, quietly (the rows stay while it runs): when the
/// app comes back to the front, a page is chosen again, or the core says what changed on the server (Tailscale's
/// screens do the same: they read one held state and a push from the core moves it). [kinds] names what changed
/// ('terminals', 'previews', 'tunnels'); null means all of them.
class ListRefresh extends ChangeNotifier {
  Set<String>? kinds;

  void refresh([Set<String>? what]) {
    kinds = what;
    notifyListeners();
  }

  /// True when a list of [kind] should read again for the last [refresh].
  bool covers(String kind) => kinds == null || kinds!.contains(kind);
}
