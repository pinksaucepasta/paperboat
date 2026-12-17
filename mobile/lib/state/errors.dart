import 'package:flutter/services.dart';

import '../core/reporting.dart';

const genericError = 'Something went wrong in Paperboat. Try again.';

/// The sentence to show for a failed core call: the core's own message, as it is. A sentence with a support
/// reference is reported with that same reference (tag support_reference) once it is shown.
String errorText(Object error) {
  if (error is PlatformException) {
    final message = error.message;
    if (message != null && message.isNotEmpty) {
      reportShown(error, message);
      return message;
    }
  }
  return genericError;
}

/// The stable code of a failed core call, "" when it has none.
String errorCode(Object error) => error is PlatformException ? error.code : '';
