"use client"

import { PlusIcon, SquareSplitHorizontalIcon, SquareSplitVerticalIcon, XIcon } from "@phosphor-icons/react"
import { useRef, useState } from "react"
import { useMachines, type Machine } from "@/lib/api"
import { terminalLabel, useShown } from "@/lib/terminal/details"
import { shortcutNames, type Direction } from "@/lib/terminal/panes"
import { cn } from "@/lib/utils"
import { MachineOptionLabel } from "@/components/machine-status"
import type { DragSource } from "@/components/terminal/drag"
import { canHostTerminal, MachineCaret } from "@/components/terminal/new-terminal"
import type { Target } from "@/components/terminal/pane-state"
import { chipId, panelId } from "@/components/terminal/use-terminals"
import { Button } from "@/components/button"
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuShortcut,
  ContextMenuSub,
  ContextMenuSubContent,
  ContextMenuSubTrigger,
  ContextMenuTrigger,
} from "@/components/context-menu"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

/** A finger held this long on "+" opens the machine menu, like a right click. */
const longPressMs = 500

/**
 * One tab. The arrow keys, Home and End walk the strip, Delete closes; right click, a long press or the keyboard's menu
 * key opens its actions. Its width is fixed, so a title that changes moves nothing.
 */
export function TabChip({
  tabKey,
  terminal,
  machine,
  showMachine,
  selected,
  closable,
  onSelect,
  onClose,
  onCloseOthers,
  onNew,
  splits,
  splitsHere,
  onSplit,
  onNextPane,
  onToTab,
  onMoveInto,
  onMoveLeft,
  onMoveRight,
  drag,
  over,
  onStep,
}: {
  tabKey: string
  terminal: { id: string; name: string; named?: boolean }
  machine?: Target
  /** The open tabs are on more than one machine. */
  showMachine: boolean
  selected: boolean
  closable: boolean
  onSelect: () => void
  onClose: (focus: "tab" | "terminal") => void
  onCloseOthers: () => void
  onNew?: () => void
  /** The menu offers panes and moving; not on a phone, which has no dragging either. */
  splits: boolean
  /** A terminal can start on this tab's machine. */
  splitsHere: boolean
  onSplit: (direction: Direction, on?: Target) => void
  /** Only when the tab has several panes. */
  onNextPane?: () => void
  onToTab?: () => void
  /** Only when another tab is shown: this one's panes beside that tab's pane with the keyboard. */
  onMoveInto?: (side: "right" | "down") => void
  onMoveLeft?: () => void
  onMoveRight?: () => void
  drag?: DragSource
  /** What a drag held over the chip does. */
  over?: Pick<React.HTMLAttributes<HTMLElement>, "onDragOver" | "onDragLeave">
  onStep: (to: 1 | -1 | "first" | "last") => void
}) {
  const steps: Record<string, 1 | -1 | "first" | "last"> = { ArrowRight: 1, ArrowLeft: -1, Home: "first", End: "last" }
  const name = terminalLabel(terminal, useShown(terminal.id))
  // An action chosen from the menu decides where focus goes; leaving the menu returns it to the tab.
  const chosen = useRef(false)
  const choose = (action: () => void) => () => {
    chosen.current = true
    action()
  }
  const names = shortcutNames(/^Mac/i.test(navigator.platform))
  const hint = (keys: string) => <ContextMenuShortcut className="pl-4">{keys}</ContextMenuShortcut>
  return (
    <ContextMenu>
      <ContextMenuTrigger
        role="presentation"
        {...drag}
        {...over}
        className={cn(
          "flex h-7 w-44 shrink-0 items-center rounded-md text-sm text-muted-foreground transition-colors hover:text-foreground sm:w-56",
          selected && "bg-accent text-foreground",
        )}
        // The middle button closes a tab, as in a browser.
        onAuxClick={(event) => event.button === 1 && closable && onClose("terminal")}
      >
        <button
          type="button"
          role="tab"
          id={chipId(tabKey)}
          aria-selected={selected}
          aria-controls={panelId(tabKey)}
          tabIndex={selected ? 0 : -1}
          title={showMachine && machine ? `${name} on ${machine.name}` : name}
          onClick={onSelect}
          onKeyDown={(event) => {
            if (event.key === "Delete" && closable) onClose("tab")
            else if (event.key in steps) onStep(steps[event.key])
            else return
            event.preventDefault()
          }}
          className="flex h-full min-w-0 flex-1 items-center gap-1.5 rounded-md px-2.5 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/30 focus-visible:ring-inset"
        >
          <span className="truncate">{name}</span>
          {showMachine && machine && (
            <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">{machine.name}</span>
          )}
        </button>
        {closable && (
          <button
            type="button"
            // The keyboard closes with Delete on the tab itself.
            tabIndex={-1}
            aria-label={`Close ${name} tab`}
            onClick={() => onClose("terminal")}
            className="mr-1 rounded-sm p-1 text-muted-foreground outline-none hover:bg-foreground/10 hover:text-foreground"
          >
            <XIcon className="size-3" />
          </button>
        )}
      </ContextMenuTrigger>
      <ContextMenuContent
        className="max-w-72"
        finalFocus={() => {
          const acted = chosen.current
          chosen.current = false
          return acted ? false : document.getElementById(chipId(tabKey))
        }}
      >
        <ContextMenuItem disabled={!onNew} onClick={onNew && choose(onNew)}>
          <PlusIcon />
          <span className="truncate">New terminal{machine?.name && ` on ${machine.name}`}</span>
        </ContextMenuItem>
        {splits && (
          <>
            <ContextMenuSeparator />
            {(["row", "column"] as const).map((direction) => (
              <ContextMenuSub key={direction}>
                <ContextMenuSubTrigger>
                  {direction === "row" ? <SquareSplitHorizontalIcon /> : <SquareSplitVerticalIcon />}
                  {direction === "row" ? "Split right" : "Split down"}
                </ContextMenuSubTrigger>
                <ContextMenuSubContent className="max-w-72">
                  <ContextMenuItem disabled={!splitsHere} onClick={choose(() => onSplit(direction))}>
                    On this machine
                    {hint(names[direction])}
                  </ContextMenuItem>
                  <SplitMachines
                    current={machine?.id}
                    onChoose={(on) => choose(() => onSplit(direction, { id: on.id, name: on.alias }))()}
                  />
                </ContextMenuSubContent>
              </ContextMenuSub>
            ))}
            {onNextPane && (
              <ContextMenuItem inset onClick={choose(onNextPane)}>
                Next pane
                {hint(names.move)}
              </ContextMenuItem>
            )}
            {onToTab && (
              <ContextMenuItem inset onClick={choose(onToTab)}>
                Move pane to new tab
              </ContextMenuItem>
            )}
            {onMoveInto && (
              <ContextMenuSub>
                <ContextMenuSubTrigger inset>Move into split</ContextMenuSubTrigger>
                <ContextMenuSubContent>
                  <ContextMenuItem onClick={choose(() => onMoveInto("right"))}>
                    <SquareSplitHorizontalIcon />
                    Right
                  </ContextMenuItem>
                  <ContextMenuItem onClick={choose(() => onMoveInto("down"))}>
                    <SquareSplitVerticalIcon />
                    Down
                  </ContextMenuItem>
                </ContextMenuSubContent>
              </ContextMenuSub>
            )}
            {(onMoveLeft || onMoveRight) && (
              <>
                <ContextMenuItem inset disabled={!onMoveLeft} onClick={onMoveLeft && choose(onMoveLeft)}>
                  Move tab left
                </ContextMenuItem>
                <ContextMenuItem inset disabled={!onMoveRight} onClick={onMoveRight && choose(onMoveRight)}>
                  Move tab right
                </ContextMenuItem>
              </>
            )}
          </>
        )}
        <ContextMenuSeparator />
        <ContextMenuItem disabled={!closable} onClick={choose(() => onClose("terminal"))}>
          <XIcon />
          Close tab
        </ContextMenuItem>
        <ContextMenuItem inset disabled={!closable} onClick={choose(onCloseOthers)}>
          Close other tabs
        </ContextMenuItem>
      </ContextMenuContent>
    </ContextMenu>
  )
}

/** The other machines a split can open on; the list is read when its menu opens. */
function SplitMachines({ current, onChoose }: { current?: string; onChoose: (machine: Machine) => void }) {
  const machines = useMachines(true)
  const others = (machines.data ?? []).filter((machine) => machine.id !== current)
  if (!others.length) return null
  return (
    <>
      <ContextMenuSeparator />
      {[...others]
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

/** "+" for the shown terminal's machine, and the menu of all machines beside it. */
export function NewTab({
  here,
  blocked,
  onNew,
}: {
  here?: Target
  /** Someone else's terminal, or a machine that went offline: "+" asks for a machine instead. */
  blocked: boolean
  onNew: (machine: Target) => void
}) {
  const [open, setOpen] = useState(false)
  const press = useRef<{ timer: number; held: boolean }>({ timer: 0, held: false })
  const endPress = (event: React.TouchEvent) => {
    window.clearTimeout(press.current.timer)
    // The tap that ends a long press must not start a terminal as well.
    if (press.current.held) event.preventDefault()
    press.current.held = false
  }
  const label = blocked || !here ? "New terminal" : `New terminal on ${here.name || "this machine"}`

  return (
    <div className="flex shrink-0 items-center">
      <Tooltip>
        <TooltipTrigger
          render={
            <Button
              size="icon-lg"
              variant="ghost"
              aria-label="New terminal"
              className="touch-manipulation text-muted-foreground select-none hover:text-foreground"
              onClick={() => (blocked || !here ? setOpen(true) : onNew(here))}
              onContextMenu={(event) => {
                event.preventDefault()
                setOpen(true)
              }}
              onTouchStart={() => {
                press.current = {
                  held: false,
                  timer: window.setTimeout(() => {
                    press.current.held = true
                    setOpen(true)
                  }, longPressMs),
                }
              }}
              onTouchMove={() => window.clearTimeout(press.current.timer)}
              onTouchEnd={endPress}
              onTouchCancel={endPress}
            />
          }
        >
          <PlusIcon />
        </TooltipTrigger>
        <TooltipContent side="bottom">{label}</TooltipContent>
      </Tooltip>
      <MachineCaret
        label="Choose a machine"
        current={here?.id}
        open={open}
        onOpenChange={setOpen}
        onChoose={(choice) => onNew({ id: choice.id, name: choice.alias })}
      />
    </div>
  )
}
