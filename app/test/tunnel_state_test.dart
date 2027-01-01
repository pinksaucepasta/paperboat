import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/ui/lists.dart';

void main() {
  final openapi = File('../server/docs/openapi.json');
  test(
    'every state a tunnel can have has words',
    () {
      final schemas = jsonDecode(
        openapi.readAsStringSync(),
      )['components']['schemas'];
      final codes =
          schemas['Tunnel']['properties']['summary_code']['enum'] as List;
      expect([
        for (final code in codes)
          if (tunnelState('active', code as String).$1 == 'Not ready') code,
      ], isEmpty);
      expect(tunnelState('active', 'something_new').$1, 'Not ready');
    },
    skip: openapi.existsSync()
        ? false
        : '../server/docs/openapi.json is not in this checkout',
  );
}
