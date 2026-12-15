import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/models.dart';

/// Whether this phone has the machine certificate installed. One owner: the browser links, the Settings row and
/// the certificate steps all read it here.
class CertModel extends ChangeNotifier {
  CertModel(this._core);

  final Core _core;
  CaInfo? info;

  /// True or false when Android says; null while unknown.
  bool? get installed => info?.installed;

  Future<void> refresh() async {
    try {
      info = await _core.caInfo();
    } catch (_) {
      info = null; // the steps show their own error when opened
    }
    notifyListeners();
  }

  void clear() {
    info = null;
    notifyListeners();
  }
}
