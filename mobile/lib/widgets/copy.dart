import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';

import '../state/app_models.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';

/// Shows one short message at a time, never a stack of them.
void showMessage(BuildContext context, String text, {SnackBarAction? action}) =>
    showMessageOn(ScaffoldMessenger.of(context), text, action: action);

/// [showMessage] for a screen that may be gone by the time there is something to say: take the messenger first.
void showMessageOn(
  ScaffoldMessengerState messenger,
  String text, {
  SnackBarAction? action,
}) {
  messenger
    ..removeCurrentSnackBar()
    ..showSnackBar(SnackBar(content: Text(text), action: action));
}

/// Copies [value] and says so; a light tap confirms it.
void copyText(BuildContext context, String value, String what) {
  unawaited(
    Clipboard.setData(ClipboardData(text: value)).catchError((Object _) {}),
  );
  AppScope.of(context).haptics.light();
  showMessage(context, 'Copied $what');
}

/// A label over a monospace value, one line, with a copy button.
class CopyRow extends StatelessWidget {
  const CopyRow({super.key, required this.label, required this.value});

  final String label;
  final String value;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Container(
      constraints: const BoxConstraints(minHeight: 56),
      padding: const EdgeInsets.only(left: Space.x4),
      child: Row(
        children: [
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  label,
                  style: Theme.of(context).textTheme.bodySmall
                      ?.copyWith(color: cs.onSurfaceVariant),
                ),
                Text(
                  value,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: AppText.mono().copyWith(color: cs.onSurface),
                ),
              ],
            ),
          ),
          IconButton(
            tooltip: 'Copy $label',
            onPressed: () => copyText(context, value, label.toLowerCase()),
            icon: const Icon(Icons.content_copy, size: 20),
          ),
        ],
      ),
    );
  }
}
