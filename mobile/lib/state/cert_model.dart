import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/models.dart';
import 'errors.dart';

/// Whether this device has the machine certificate installed. One owner: the browser links, the Settings row and
/// the certificate steps all read it here.
class CertModel extends ChangeNotifier {
  CertModel(this._core);

  final Core _core;
  CaInfo? info;

  /// Why the certificate could not be read, for the steps to show.
  String? error;

  /// The file name the certificate was last saved as in Downloads, kept so the steps still say so when the person
  /// comes back to them; null until saved in this run.
  String? savedAs;

  /// True or false when Android says; null while unknown.
  bool? get installed => info?.installed;

  Future<void> refresh() async {
    try {
      info = await _core.caInfo();
      error = null;
    } catch (e) {
      info = null;
      error = errorText(e);
    }
    notifyListeners();
  }

  void markSaved(String fileName) {
    savedAs = fileName;
    notifyListeners();
  }

  void clear() {
    info = null;
    savedAs = null;
    error = null;
    notifyListeners();
  }
}
