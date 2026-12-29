// A service's Wake and port check must be followed until the server says how they ended.
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/ui/service_sheet.dart';

import 'fake_core.dart';
import 'harness.dart';

PublishedService _host({bool checking = false, String wake = ''}) =>
    PublishedService(
      id: 's1',
      name: 'desktop',
      mac: 'aa:bb:cc:dd:ee:ff',
      portsChecking: checking,
      wakeState: wake,
    );

Future<ServicesModel> _model(WidgetTester tester, FakeCore core) async {
  final models = await pumpApp(tester, core);
  return ServicesModel(core, models.pages, nas);
}

int _reads(FakeCore core) =>
    core.calls.where((c) => c.startsWith('services.list')).length;

void main() {
  testWidgets('a port check is followed again after an earlier long one', (
    tester,
  ) async {
    final core = FakeCore()..services = [_host(checking: true)];
    final model = await _model(tester, core);
    await model.read();
    for (var i = 0; i < 100; i++) {
      await tester.pump(const Duration(seconds: 2));
    }
    core.services = [_host()];
    await model.read();
    core.services = [_host(checking: true)];
    await model.read();
    final before = _reads(core);
    await tester.pump(const Duration(seconds: 2));
    expect(_reads(core), greaterThan(before));
    model.dispose();
  });

  testWidgets('a wake is followed when the read right after it failed', (
    tester,
  ) async {
    final core = FakeCore()..services = [_host()];
    final model = await _model(tester, core);
    await model.read();
    core.servicesError = failure('unreachable', 'No answer.');
    await model.press(model.services!.single);
    core.servicesError = null;
    core.services = [_host(wake: 'waiting')];
    await tester.pump(const Duration(seconds: 2));
    await settle(tester);
    expect(model.services!.single.wakeState, 'waiting');
    model.dispose();
  });
}
