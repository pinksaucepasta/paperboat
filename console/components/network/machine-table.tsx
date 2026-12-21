"use client"

import type { Node } from "@/lib/network"
import { MachineRow } from "@/components/network/machine-row"
import { TableRowsSkeleton } from "@/components/skeletons"

/** The machines of a region's Edges or Relays section: name and status dot, version, status, last seen, menu. */
export function MachineTable({ nodes, loading }: { nodes: Node[]; loading?: boolean }) {
  return (
    <table className="w-full table-fixed text-sm">
      <colgroup>
        <col className="w-[40%] sm:w-[30%]" />
        <col className="hidden w-[14%] sm:table-column" />
        <col />
        <col className="hidden w-[14%] lg:table-column" />
        <col className="w-12" />
      </colgroup>
      <thead className="border-b border-divider text-left text-xs text-muted-foreground">
        <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
          <th>Machine</th>
          <th className="hidden sm:table-cell">Version</th>
          <th>Status</th>
          <th className="hidden lg:table-cell">Last seen</th>
          <th className="w-12" aria-label="Actions" />
        </tr>
      </thead>
      <tbody className="divide-y divide-divider border-b border-divider">
        {loading ? (
          <TableRowsSkeleton
            rows={2}
            columns={[
              { bar: "w-24", dot: true },
              { className: "hidden sm:table-cell", bar: "w-12" },
              { bar: "w-16" },
              { className: "hidden lg:table-cell", bar: "w-14" },
              { empty: true },
            ]}
          />
        ) : (
          nodes.map((node) => <MachineRow key={node.id} node={node} />)
        )}
      </tbody>
    </table>
  )
}
