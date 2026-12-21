import 'package:flutter/widgets.dart';

/// The routes on the app's Navigator, in order (the Navigator does not list them). Used to close every screen above
/// Home at once when the session starts over.
class RouteStack extends NavigatorObserver {
  final _routes = <Route<dynamic>>[];

  @override
  void didPush(Route<dynamic> route, Route<dynamic>? previousRoute) =>
      _routes.add(route);

  @override
  void didPop(Route<dynamic> route, Route<dynamic>? previousRoute) =>
      _routes.remove(route);

  @override
  void didRemove(Route<dynamic> route, Route<dynamic>? previousRoute) =>
      _routes.remove(route);

  @override
  void didReplace({Route<dynamic>? newRoute, Route<dynamic>? oldRoute}) {
    final at = oldRoute == null ? -1 : _routes.indexOf(oldRoute);
    if (at >= 0) _routes.removeAt(at);
    if (newRoute != null) {
      _routes.insert(at < 0 ? _routes.length : at, newRoute);
    }
  }

  /// Removes every route above the first, top first, without the pop animation: the screens under a sign-out are
  /// not worth watching leave, and animated pops would sit painted over the screen that replaces them.
  void closeAboveFirst() {
    final nav = navigator;
    if (nav == null) return;
    for (final route in _routes.skip(1).toList().reversed) {
      nav.removeRoute(route);
    }
  }
}
