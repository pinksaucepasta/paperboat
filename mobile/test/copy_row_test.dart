import 'package:flutter/rendering.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart' show RichText;
import 'package:paperboat/core/models.dart';
import 'package:paperboat/widgets/copy.dart';

import 'fake_core.dart';
import 'harness.dart';

void main() {
  test('a value is cut in the middle, and both ends stay', () {
    expect(shortenMiddle('nas', 5), 'nas');
    expect(shortenMiddle('machine', 7), 'machine');
    expect(shortenMiddle('machine_0123', 7), 'mac…123');
    expect(shortenMiddle('machine_0123', 8), 'mach…123');
    expect(shortenMiddle('machine_0123', 0), '…');
  });

  for (final (name, size, scale) in [
    ('a narrow phone', const Size(320, 568), 1.0),
    ('large text', phone, 2.0),
  ]) {
    testWidgets('long values keep to one line and copy whole on $name', (
      tester,
    ) async {
      String? copied;
      tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.platform,
        (call) async {
          if (call.method == 'Clipboard.setData') {
            copied = (call.arguments as Map)['text'] as String;
          }
          return null;
        },
      );
      addTearDown(
        () => tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
          SystemChannels.platform,
          null,
        ),
      );
      final core = FakeCore()..onMachines = () async => MachineList([studio]);
      await pumpApp(tester, core, size: size, textScale: scale);
      await reach(tester, find.byTooltip('Actions for studio-workstation'));
      await tester.tap(find.byTooltip('Actions for studio-workstation'));
      await settle(tester);
      await tester.tap(find.text('Details'));
      await settle(tester);
      for (final value in [
        studio.dnsName!,
        studio.version!,
        studio.workspaceRoot!,
        studio.id,
        studio.publicIdentityKey!,
      ]) {
        final row = copyRow(value);
        await reach(tester, row);
        final shown = find.descendant(
          of: row,
          matching: find.textContaining('…'),
        );
        expect(shown, findsOneWidget, reason: value);
        final text = tester.renderObject<RenderParagraph>(
          find.descendant(of: shown, matching: find.byType(RichText)),
        );
        expect(text.didExceedMaxLines, isFalse, reason: value);
        await tester.tap(shown);
        await tester.pump();
        expect(copied, value);
      }
      expect(tester.takeException(), isNull);
    });
  }
}
