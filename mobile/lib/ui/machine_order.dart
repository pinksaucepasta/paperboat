import '../core/models.dart';

/// The machines of a picker sheet in the order it first showed them: online first (ready to take files before the
/// others), then by name. The list
/// refreshes while the sheet is open (every 30 s, or when a machine goes offline); rows that moved under a finger
/// would send the file to the wrong machine, so a machine keeps its place and only its state changes. Machines that
/// appear later come last; machines that are gone drop out.
class MachineOrder {
  var _ids = <String>[];

  /// [ready] says which machines can do what the picker is for (take files, unless it says otherwise), [can] which of
  /// the others can be chosen too.
  List<Machine> of(
    List<Machine> all, {
    bool Function(Machine m)? ready,
    bool Function(Machine m)? can,
  }) {
    final byId = {for (final m in all) m.id: m};
    // Ready first, then the rest online, then offline, then those that cannot
    // be chosen; by name within each.
    int rank(Machine m) => switch (m) {
      _ when ready?.call(m) ?? m.filesReady => 0,
      _ when !(can?.call(m) ?? true) => 3,
      _ => m.online ? 1 : 2,
    };
    final fresh =
        ([...all]..sort((a, b) {
              final r = rank(a).compareTo(rank(b));
              return r != 0
                  ? r
                  : a.alias.toLowerCase().compareTo(b.alias.toLowerCase());
            }))
            .map((m) => m.id)
            .where((id) => !_ids.contains(id));
    _ids = [..._ids.where(byId.containsKey), ...fresh];
    return [for (final id in _ids) byId[id]!];
  }
}
