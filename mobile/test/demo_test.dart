import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/main.dart';

void main() {
  test('demo app is a widget', () {
    expect(const TerminalDemo(), isA<Widget>());
  });
}
