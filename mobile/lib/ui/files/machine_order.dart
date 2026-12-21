import '../../core/models.dart';

/// The machines of a picker sheet in the order it first showed them: ready ones first, the rest under them. The list
/// refreshes while the sheet is open (every 30 s, or when a machine goes offline); rows that moved under a finger
/// would send the file to the wrong machine, so a machine keeps its place and only its state changes. Machines that
/// appear later come last; machines that are gone drop out.
class MachineOrder {
  var _ids = <String>[];

  List<Machine> of(List<Machine> all) {
    final byId = {for (final m in all) m.id: m};
    final fresh = [
      ...all.where((m) => m.filesReady),
      ...all.where((m) => !m.filesReady),
    ].map((m) => m.id).where((id) => !_ids.contains(id));
    _ids = [..._ids.where(byId.containsKey), ...fresh];
    return [for (final id in _ids) byId[id]!];
  }
}
