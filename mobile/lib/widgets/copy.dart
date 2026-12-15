import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:phosphor_flutter/phosphor_flutter.dart';

import '../state/app_models.dart';
import '../theme/app_theme.dart';
import '../theme/tokens.dart';

/// Shows one short message at a time, never a stack of them.
void showMessage(BuildContext context, String text, {SnackBarAction? action}) {
  ScaffoldMessenger.of(context)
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
    final t = Tokens.of(context);
    return Container(
      constraints: const BoxConstraints(minHeight: 56),
      padding: const EdgeInsets.only(left: Space.x4),
      decoration: BoxDecoration(
        border: Border(bottom: BorderSide(color: t.divider)),
      ),
      child: Row(
        children: [
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  label,
                  style: Theme.of(context).textTheme.bodySmall
                      ?.copyWith(color: t.mutedForeground),
                ),
                Text(
                  value,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: AppText.mono().copyWith(color: t.foreground),
                ),
              ],
            ),
          ),
          IconButton(
            tooltip: 'Copy $label',
            onPressed: () => copyText(context, value, label.toLowerCase()),
            icon: const PhosphorIcon(PhosphorIconsRegular.copy, size: 20),
          ),
        ],
      ),
    );
  }
}
