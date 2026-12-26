import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

/// Adds the licences of what the app bundles outside pub packages (fonts, OS marks) to the licences page.
void registerLicences() {
  const files = {
    'Figtree (font)': 'assets/fonts/OFL-Figtree.txt',
    'JetBrains Mono (font)': 'assets/fonts/OFL-JetBrainsMono.txt',
    'Simple Icons (OS marks)': 'assets/icons/LICENSE-simple-icons.txt',
  };
  LicenseRegistry.addLicense(() async* {
    for (final MapEntry(key: name, value: path) in files.entries) {
      yield LicenseEntryWithLineBreaks([
        name,
      ], await rootBundle.loadString(path));
    }
  });
}
