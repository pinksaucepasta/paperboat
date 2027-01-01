import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';

import '../state/app_models.dart';
import '../theme/app_theme.dart';
import 'tap_row.dart';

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
  showMessage(context, '${what[0].toUpperCase()}${what.substring(1)} copied');
}

/// "Machine ID" inside a sentence: "machine ID". A word in capitals ("IP", "VPN address") stays as it is.
String lowerFirst(String s) => s.length > 1 && s[1] == s[1].toLowerCase()
    ? s[0].toLowerCase() + s.substring(1)
    : s;

/// [value] cut in the middle to [length] characters: "machine_0123…9abcdef". Ids and addresses differ at both ends.
String shortenMiddle(String value, int length) {
  final all = value.characters;
  if (all.length <= length) return value;
  if (length < 3) return '…';
  final head = length ~/ 2;
  return '${all.take(head)}…${all.takeLast(length - 1 - head)}';
}

/// A label over a monospace value on one line, shortened in the middle when it does not fit. A tap on the row or its
/// button copies the whole value, which a screen reader also hears. [marks] sit next to the label.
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
    void copy() => copyText(context, value, lowerFirst(label));
    return TapRow(
      onTap: copy,
      trailing: IconButton(
        tooltip: 'Copy ${lowerFirst(label)}',
        onPressed: copy,
        icon: const Icon(Icons.content_copy, size: 20),
      ),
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
          _OneLine(value, style: AppText.mono().copyWith(color: cs.onSurface)),
        ],
      ),
    );
  }
}

class _OneLine extends StatelessWidget {
  const _OneLine(this.value, {required this.style});

  final String value;

  /// A monospace style: every character is as wide as the next.
  final TextStyle style;

  @override
  Widget build(BuildContext context) {
    final character = TextPainter(
      // As Text draws it, with the inherited letter spacing.
      text: TextSpan(
        text: '0',
        style: DefaultTextStyle.of(context).style.merge(style),
      ),
      textDirection: TextDirection.ltr,
      textScaler: MediaQuery.textScalerOf(context),
    )..layout();
    final width = character.width;
    character.dispose();
    return LayoutBuilder(
      builder: (context, box) => Text(
        shortenMiddle(value, box.maxWidth ~/ width),
        semanticsLabel: value,
        maxLines: 1,
        softWrap: false,
        overflow: TextOverflow.ellipsis,
        style: style,
      ),
    );
  }
}
