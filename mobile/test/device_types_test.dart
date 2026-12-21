import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/device_types.dart';

/// Every `enum` list in [node] that holds [marker].
void _enums(Object? node, String marker, List<List<Object?>> found) {
  if (node is Map) {
    final e = node['enum'];
    if (e is List && e.contains(marker)) found.add(e);
    for (final v in node.values) {
      _enums(v, marker, found);
    }
  } else if (node is List) {
    for (final v in node) {
      _enums(v, marker, found);
    }
  }
}

void main() {
  test('the ids are the server list: one id each, in the picker order', () {
    expect(
      [for (final t in deviceTypes) t.id],
      [
        'laptop',
        'desktop',
        'server',
        'cloud',
        'mac-mini',
        'mac-studio',
        'raspberry-pi',
        'phone',
        'linux',
        'macos',
        'windows',
        'android',
      ],
    );
    expect(deviceTypes.map((t) => t.id).toSet().length, deviceTypes.length);
    expect(deviceTypeOf('server')?.label, 'Server');
    expect(deviceTypeOf(''), isNull);
    expect(deviceTypeOf('toaster'), isNull);
  });

  test('the logos draw no Material icon, the kinds do', () {
    const logos = {'linux', 'macos', 'windows', 'android'};
    for (final t in deviceTypes) {
      expect(t.icon == null, logos.contains(t.id), reason: t.id);
    }
  });

  final openapi = File('../server/docs/openapi.json');
  test(
    "the list equals the id enum in the server's OpenAPI file",
    () {
      final found = <List<Object?>>[];
      _enums(jsonDecode(openapi.readAsStringSync()), 'raspberry-pi', found);
      expect(
        found,
        isNotEmpty,
        reason: 'no device type enum in the OpenAPI file',
      );
      final dart = [for (final t in deviceTypes) t.id];
      for (final e in found) {
        // The effective type may also be "" (unknown): that is no id.
        expect([
          for (final v in e)
            if (v is String && v.isNotEmpty) v,
        ], dart);
      }
    },
    // CI checks out the whole repo; a checkout of mobile/ alone has no server to compare with.
    skip: openapi.existsSync()
        ? false
        : '../server/docs/openapi.json is not in this checkout',
  );
}
