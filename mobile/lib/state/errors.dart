import 'package:flutter/services.dart';

import '../core/reporting.dart';

const genericError = 'Something went wrong in Paperboat. Try again.';

/// The sentence to show for a failed core call: the core's own message, as it is. A failure with a support
/// reference (the PlatformException's details) is reported with that reference (tag support_reference) once it is shown.
String errorText(Object error) {
  if (error is PlatformException) {
    final message = error.message;
    if (message != null && message.isNotEmpty) {
      reportShown(error);
      return message;
    }
  }
  return genericError;
}

/// The stable code of a failed core call, "" when it has none.
String errorCode(Object error) => error is PlatformException ? error.code : '';
