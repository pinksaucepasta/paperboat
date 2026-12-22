import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/theme/app_theme.dart';
import 'package:paperboat/widgets/reason_card.dart';

Future<ColorScheme> pumpCard(
  WidgetTester tester,
  Brightness brightness,
  Widget card,
) async {
  final scheme = brandScheme(brightness);
  await tester.pumpWidget(
    MaterialApp(
      theme: buildTheme(scheme),
      home: Scaffold(body: Center(child: card)),
    ),
  );
  return scheme;
}

Color? cardColor(WidgetTester tester) =>
    tester.widget<Card>(find.byType(Card)).color;

/// The style the button named [label] takes from the card around it; it sets none of its own.
ButtonStyle outlined(WidgetTester tester, String label) {
  final button = find.widgetWithText(OutlinedButton, label);
  expect(tester.widget<OutlinedButton>(button).style, isNull);
  return OutlinedButtonTheme.of(tester.element(button)).style!;
}

void main() {
  for (final brightness in Brightness.values) {
    testWidgets('a plain card’s button has an outline that shows '
        '($brightness)', (tester) async {
      final cs = await pumpCard(
        tester,
        brightness,
        ReasonCard(
          icon: Icons.lock_outline,
          title: 'Not allowed',
          action: OutlinedButton(
            onPressed: () {},
            child: const Text('Open console'),
          ),
        ),
      );
      final button = outlined(tester, 'Open console');
      expect(button.side!.resolve({})!.color, cs.onSurfaceVariant);
    });

    // Pink wash, buttons in the error roles: a periwinkle tonal button on pink read as two unrelated colours.
    testWidgets(
      'an error card takes the error roles, buttons too ($brightness)',
      (tester) async {
        final cs = await pumpCard(
          tester,
          brightness,
          ProblemCard(
            title: 'Could not load',
            message: 'Try later',
            onRetry: () {},
          ),
        );
        expect(cardColor(tester), cs.errorContainer);
        final retry = outlined(tester, 'Retry');
        expect(retry.foregroundColor!.resolve({}), cs.onErrorContainer);
        expect(retry.side!.resolve({})!.color, cs.onErrorContainer);
        final copy = tester.widget<TextButton>(
          find.ancestor(
            of: find.text('Copy details'),
            matching: find.bySubtype<TextButton>(),
          ),
        );
        expect(copy.style!.foregroundColor!.resolve({}), cs.onErrorContainer);
      },
    );

    testWidgets('a warning card is the tertiary container ($brightness)', (
      tester,
    ) async {
      final cs = await pumpCard(
        tester,
        brightness,
        const ReasonCard(
          icon: Icons.dns_outlined,
          title: 'Private DNS is set',
          fix: 'Set it to Automatic.',
          tone: ReasonTone.warning,
        ),
      );
      expect(cardColor(tester), cs.tertiaryContainer);
      expect(
        tester.widget<Icon>(find.byIcon(Icons.dns_outlined)).color,
        cs.onTertiaryContainer,
      );
    });
  }
}
