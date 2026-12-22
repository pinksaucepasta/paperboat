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

/// "Machine ID" inside a sentence: "machine ID". A word in capitals ("IP", "VPN address") stays as it is.
String lowerFirst(String s) => s.length > 1 && s[1] == s[1].toLowerCase()
    ? s[0].toLowerCase() + s.substring(1)
    : s;

/// A label over a monospace value with a copy button. A long value wraps, so what is copied can be read. [marks] sit
/// next to the label.
class CopyRow extends StatelessWidget {
  const CopyRow({
    super.key,
    required this.label,
    required this.value,
    this.marks = const [],
  });

  final String label;
  final String value;
  final List<Widget> marks;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Container(
      constraints: const BoxConstraints(minHeight: 56),
      padding: const EdgeInsets.only(
        left: Space.x4,
        right: Space.x1,
        top: Space.x1,
        bottom: Space.x1,
      ),
      child: Row(
        children: [
          Expanded(
            child: MergeSemantics(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(
                    children: [
                      Flexible(
                        child: Text(
                          label,
                          style: Theme.of(context).textTheme.bodySmall
                              ?.copyWith(color: cs.onSurfaceVariant),
                        ),
                      ),
                      ...marks,
                    ],
                  ),
                  Text(
                    value,
                    maxLines: 3,
                    overflow: TextOverflow.ellipsis,
                    style: AppText.mono().copyWith(color: cs.onSurface),
                  ),
                ],
              ),
            ),
          ),
          IconButton(
            tooltip: 'Copy ${lowerFirst(label)}',
            onPressed: () => copyText(context, value, lowerFirst(label)),
            icon: const Icon(Icons.content_copy, size: 20),
          ),
        ],
      ),
    );
  }
}
