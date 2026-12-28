"use client"

import { SquareSplitHorizontalIcon, SquareSplitVerticalIcon } from "@phosphor-icons/react"
import { useMachines, type Machine } from "@/lib/api"
import { shortcutNames, type Direction } from "@/lib/terminal/panes"
import { MachineOptionLabel } from "@/components/machine-status"
import { canHostTerminal } from "@/components/terminal/new-terminal"
import type { Target } from "@/components/terminal/pane-state"
import {
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuShortcut,
  ContextMenuSub,
  ContextMenuSubContent,
  ContextMenuSubTrigger,
} from "@/components/context-menu"

/** "Split right" and "Split down" of a tab's or a pane's menu: on this machine, or on any other. */
export function SplitItems({
  current,
  here,
  onSplit,
}: {
  current?: string
  /** A terminal can start on this machine. */
  here: boolean
  onSplit: (direction: Direction, on?: Target) => void
}) {
  const names = shortcutNames(/^Mac/i.test(navigator.platform))
  return (["row", "column"] as const).map((direction) => (
    <ContextMenuSub key={direction}>
      <ContextMenuSubTrigger>
        {direction === "row" ? <SquareSplitHorizontalIcon /> : <SquareSplitVerticalIcon />}
        {direction === "row" ? "Split right" : "Split down"}
      </ContextMenuSubTrigger>
      <ContextMenuSubContent className="max-w-72">
        <ContextMenuItem disabled={!here} onClick={() => onSplit(direction)}>
          On this machine
          <ContextMenuShortcut className="pl-4">{names[direction]}</ContextMenuShortcut>
        </ContextMenuItem>
        <OtherMachines current={current} onChoose={(on) => onSplit(direction, { id: on.id, name: on.alias })} />
      </ContextMenuSubContent>
    </ContextMenuSub>
  ))
}

/** The list is read when its menu opens. */
function OtherMachines({ current, onChoose }: { current?: string; onChoose: (machine: Machine) => void }) {
  const machines = useMachines(true)
  const others = (machines.data ?? []).filter((machine) => machine.id !== current)
  if (!others.length) return null
  return (
    <>
      <ContextMenuSeparator />
      {others
        .sort((a, b) => Number(canHostTerminal(b)) - Number(canHostTerminal(a)))
        .map((machine) => (
          <ContextMenuItem
            key={machine.id}
            className="gap-2"
            disabled={!canHostTerminal(machine)}
            onClick={() => onChoose(machine)}
          >
            <MachineOptionLabel machine={machine} />
          </ContextMenuItem>
        ))}
    </>
  )
}
