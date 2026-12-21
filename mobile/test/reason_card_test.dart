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

void main() {
  for (final brightness in Brightness.values) {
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
        final retry = tester.widget<OutlinedButton>(
          find.widgetWithText(OutlinedButton, 'Retry'),
        );
        expect(retry.style!.foregroundColor!.resolve({}), cs.onErrorContainer);
        expect(retry.style!.side!.resolve({})!.color, cs.onErrorContainer);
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
