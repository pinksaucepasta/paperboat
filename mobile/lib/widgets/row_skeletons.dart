import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';
import 'skeleton.dart';
import 'tap_row.dart';

/// The skeletons of the app's row types, each built from the real row's own layout (same height, same lines), so the
/// content that replaces one does not move. Nothing else in the app builds a [Skeleton].

/// A machine row: the avatar tile and three lines (name, name address, IP).
class MachineRowSkeleton extends StatelessWidget {
  const MachineRowSkeleton({super.key, required this.widthFactor});

  final double widthFactor;

  @override
  Widget build(BuildContext context) {
    return TapRow(
      minHeight: 72,
      child: Row(
        children: [
          const Skeleton(width: 40, height: 40),
          const SizedBox(width: Space.x3),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                FractionallySizedBox(
                  widthFactor: 0.4 * widthFactor,
                  child: const Skeleton(height: 16),
                ),
                const SizedBox(height: Space.x2),
                FractionallySizedBox(
                  widthFactor: 0.6 * widthFactor,
                  child: const Skeleton(height: 13),
                ),
                const SizedBox(height: 6),
                FractionallySizedBox(
                  widthFactor: 0.45 * widthFactor,
                  child: const Skeleton(height: 13),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

/// Five machine rows.
class MachineListSkeleton extends StatelessWidget {
  const MachineListSkeleton({super.key});

  @override
  Widget build(BuildContext context) => Column(
    children: [
      for (var i = 0; i < 5; i++)
        MachineRowSkeleton(widthFactor: i.isEven ? 1 : 0.8),
    ],
  );
}

/// A two-line list row: a name and a detail (terminals, previews, tunnels, the Inbox).
class TwoLineRowSkeleton extends StatelessWidget {
  const TwoLineRowSkeleton({super.key});

  @override
  Widget build(BuildContext context) => const TapRow(
    child: Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Skeleton(width: 160, height: 16),
        SizedBox(height: Space.x2),
        Skeleton(width: 100, height: 13),
      ],
    ),
  );
}

/// Several two-line rows, for a list's first load.
class TwoLineListSkeleton extends StatelessWidget {
  const TwoLineListSkeleton({super.key, this.rows = 6});

  final int rows;

  @override
  Widget build(BuildContext context) => Column(
    children: [for (var i = 0; i < rows; i++) const TwoLineRowSkeleton()],
  );
}

/// A screen of text, until it loads.
class LinesSkeleton extends StatelessWidget {
  const LinesSkeleton({super.key});

  @override
  Widget build(BuildContext context) => const Padding(
    padding: EdgeInsets.all(Space.x4),
    child: Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Skeleton(width: 220, height: 20),
        SizedBox(height: Space.x4),
        Skeleton(height: 14),
        SizedBox(height: Space.x2),
        Skeleton(height: 14),
        SizedBox(height: Space.x2),
        Skeleton(width: 180, height: 14),
      ],
    ),
  );
}

/// A row of the Terminals, Previews and Tunnels lists: a status dot and three lines (name, where, state).
class ListRowSkeleton extends StatelessWidget {
  const ListRowSkeleton({super.key, required this.widthFactor});

  final double widthFactor;

  @override
  Widget build(BuildContext context) {
    return TapRow(
      child: Row(
        children: [
          const Skeleton(width: 8, height: 8),
          const SizedBox(width: Space.x3),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                FractionallySizedBox(
                  widthFactor: 0.3 * widthFactor,
                  child: const Skeleton(height: 16),
                ),
                const SizedBox(height: Space.x2),
                FractionallySizedBox(
                  widthFactor: 0.55 * widthFactor,
                  child: const Skeleton(height: 13),
                ),
                const SizedBox(height: 6),
                FractionallySizedBox(
                  widthFactor: 0.4 * widthFactor,
                  child: const Skeleton(height: 13),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

/// Six list rows, for a PagedList's first load.
class ListSkeleton extends StatelessWidget {
  const ListSkeleton({super.key});

  @override
  Widget build(BuildContext context) => Column(
    children: [
      for (var i = 0; i < 6; i++)
        ListRowSkeleton(widthFactor: i.isEven ? 1 : 0.8),
    ],
  );
}

/// The Usage screen's three cards: included traffic, the period, the top machines.
class UsageSkeleton extends StatelessWidget {
  const UsageSkeleton({super.key});

  @override
  Widget build(BuildContext context) => Semantics(
    label: 'Loading usage',
    child: const Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Skeleton(height: 130),
        SizedBox(height: Space.x2),
        Skeleton(height: 132),
        SizedBox(height: Space.x2),
        Skeleton(height: 280),
      ],
    ),
  );
}
