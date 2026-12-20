import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/page_cache.dart';

void main() {
  Paged<String> page(String item) => Paged([item], 1, null, workspace: 'w');

  test('reads back what was written, by key', () {
    final cache = PageCache()..write('a', page('x'));
    expect(cache.read<String>('a')!.items, ['x']);
    expect(cache.read<String>('a')!.workspace, 'w');
    expect(cache.read<String>('b'), isNull);
  });

  test('clear forgets every page', () {
    final cache = PageCache()
      ..write('a', page('x'))
      ..clear();
    expect(cache.read<String>('a'), isNull);
  });

  test('keeps the newest 64 pages; a page written again counts as newest', () {
    final cache = PageCache();
    for (var i = 0; i < 64; i++) {
      cache.write('k$i', page('$i'));
    }
    cache.write('k0', page('again')); // k1 is now the oldest
    cache.write('k64', page('64'));
    expect(cache.read<String>('k1'), isNull);
    expect(cache.read<String>('k0')!.items, ['again']);
    expect(cache.read<String>('k64'), isNotNull);
  });
}
