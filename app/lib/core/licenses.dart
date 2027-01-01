import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

/// Adds the licenses of what the app bundles outside pub packages to the licenses page.
void registerLicences() {
  const files = {
    'Figtree (font)': 'assets/fonts/OFL-Figtree.txt',
    'JetBrains Mono (font)': 'assets/fonts/OFL-JetBrainsMono.txt',
    'Simple Icons (OS marks)': 'assets/icons/LICENSE-simple-icons.txt',
    'Ghostty (terminal)': 'assets/licenses/ghostty.txt',
    'T3 Code (terminal view)': 'assets/licenses/t3code.txt',
    'AndroidX, UnifiedPush': 'assets/licenses/android.txt',
    'Tailscale (network)': 'assets/licenses/tailscale.txt',
    // Written by tools/build-core.sh: the Go libraries inside the app.
    'Go libraries': 'assets/licenses/go.txt',
  };
  LicenseRegistry.addLicense(() async* {
    for (final MapEntry(key: name, value: path) in files.entries) {
      yield LicenseEntryWithLineBreaks([
        name,
      ], await rootBundle.loadString(path));
    }
  });
}
