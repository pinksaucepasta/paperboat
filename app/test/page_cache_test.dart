import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/page_cache.dart';

void main() {
  Paged<String> page(String item) => Paged([item], 1, null, workspace: 'w');

  test('reads back what was written, by key', () {
    final cache = PageCache()..write('a', page('x'), scope: 0);
    expect(cache.read<String>('a')!.items, ['x']);
    expect(cache.read<String>('a')!.workspace, 'w');
    expect(cache.read<String>('b'), isNull);
  });

  test('clear forgets every page', () {
    final cache = PageCache()
      ..write('a', page('x'), scope: 0)
      ..clear();
    expect(cache.read<String>('a'), isNull);
  });

  test('a reply that started before a clear is not written after it', () {
    final cache = PageCache();
    final started = cache.scope;
    cache.clear(); // a workspace or account switch, or a sign-out
    cache.write('a', page('old'), scope: started);
    expect(cache.read<String>('a'), isNull);
    cache.write('a', page('new'), scope: cache.scope);
    expect(cache.read<String>('a')!.items, ['new']);
  });

  test('keeps the newest 64 pages; a page written again counts as newest', () {
    final cache = PageCache();
    for (var i = 0; i < 64; i++) {
      cache.write('k$i', page('$i'), scope: 0);
    }
    cache.write('k0', page('again'), scope: 0); // k1 is now the oldest
    cache.write('k64', page('64'), scope: 0);
    expect(cache.read<String>('k1'), isNull);
    expect(cache.read<String>('k0')!.items, ['again']);
    expect(cache.read<String>('k64'), isNotNull);
  });
}
