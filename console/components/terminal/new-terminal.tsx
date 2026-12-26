"use client"

import { CaretDownIcon, PlusIcon } from "@phosphor-icons/react"
import { useMemo, useRef } from "react"
import { useMachines, useWorkspace, type Machine } from "@/lib/api"
import { cn } from "@/lib/utils"
import { pickerOption } from "@/components/crumb-picker"
import { MachineOptionLabel } from "@/components/machine-status"
import { Button } from "@/components/button"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { useShellState } from "@/lib/use-shell-state"

/** A machine can host a terminal when it's online, you may open terminals on it, and it runs the terminal host. */
export function canHostTerminal(machine: Machine): boolean {
  const host = machine.capabilities?.terminal_host
  return (
    machine.online &&
    machine.state === "online" &&
    (machine.permissions?.includes("terminal") ?? false) &&
    !!host?.configured &&
    !!host.observed
  )
}

/** Terminals open in their own browser tab; `/terminals/new` starts the shell there (see NewTerminalPage). */
export function openNewTerminal(machine: Pick<Machine, "id">, workspaceId: string) {
  const params = new URLSearchParams({ machine: machine.id, workspace: workspaceId })
  window.open(`/terminals/new?${params}`, "_blank", "noopener")
}

/** Opens a new terminal in a new tab: on `machine` directly, or on one picked from the workspace's machines. */
export function NewTerminalButton({ machine, variant }: { machine?: Machine; variant?: "secondary" }) {
  const workspace = useWorkspace()
  const start = (target: Machine) => openNewTerminal(target, workspace?.id ?? "personal")
  if (!machine) return <MachinePickerButton onChoose={start} variant={variant} />
  const ready = canHostTerminal(machine)
  return (
    <Tooltip>
      {/* A disabled button gets no pointer events, so the tooltip sits on a wrapper. */}
      <TooltipTrigger render={<span className="inline-flex" />}>
        <Button size="lg" variant={variant} disabled={!ready} onClick={() => start(machine)}>
          <PlusIcon data-icon="inline-start" />
          New terminal
        </Button>
      </TooltipTrigger>
      {!ready && <TooltipContent>{machine.alias} is offline or can’t host terminals</TooltipContent>}
    </Tooltip>
  )
}

function MachinePickerButton({ onChoose, variant }: { onChoose: (machine: Machine) => void; variant?: "secondary" }) {
  const [open, setOpen] = useShellState("terminal/new-terminal.tsx:open", false)
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger render={<Button size="lg" variant={variant} />}>
        <PlusIcon data-icon="inline-start" />
        New terminal
      </PopoverTrigger>
      <MachineMenuContent
        open={open}
        onChoose={(machine) => {
          setOpen(false)
          onChoose(machine)
        }}
      />
    </Popover>
  )
}

/** The small arrow beside a button that acts on this machine: the same on any of the machines. */
export function MachineCaret({
  label,
  listLabel,
  current,
  open,
  onOpenChange,
  onChoose,
}: {
  /** What the arrow is called, and what its list of machines is called. */
  label: string
  listLabel?: string
  current?: string
  open: boolean
  onOpenChange: (open: boolean) => void
  onChoose: (machine: Machine) => void
}) {
  // What is chosen takes the focus; leaving the menu without a choice returns it to the arrow.
  const chosen = useRef(false)
  return (
    <Popover open={open} onOpenChange={onOpenChange}>
      <PopoverTrigger
        render={
          <Button
            size="icon-lg"
            variant="ghost"
            aria-label={label}
            className="w-5 text-muted-foreground hover:text-foreground"
          />
        }
      >
        <CaretDownIcon className="size-3" />
      </PopoverTrigger>
      <MachineMenuContent
        open={open}
        label={listLabel}
        current={current}
        finalFocus={() => {
          const acted = chosen.current
          chosen.current = false
          return !acted
        }}
        onChoose={(machine) => {
          chosen.current = true
          onOpenChange(false)
          onChoose(machine)
        }}
      />
    </Popover>
  )
}

/** With more machines than this the menu shows its search field; typing narrows a shorter list too. */
const searchFrom = 8

/** The machines a terminal can be opened on: those that are ready first, the others below them, unavailable. */
export function MachineMenuContent({
  open,
  current,
  onChoose,
  finalFocus,
  label = "New terminal on",
}: {
  open: boolean
  label?: string
  /** The machine this terminal is on, in bold. */
  current?: string
  onChoose: (machine: Machine) => void
  finalFocus?: React.ComponentProps<typeof PopoverContent>["finalFocus"]
}) {
  // Read when the menu opens: a page without it open shows none of them.
  const machines = useMachines(open, open)
  // The server's name order, kept within both halves.
  const list = useMemo(
    () => [...(machines.data ?? [])].sort((a, b) => Number(canHostTerminal(b)) - Number(canHostTerminal(a))),
    [machines.data],
  )
  const searchable = list.length > searchFrom
  return (
    <PopoverContent align="end" className="w-80 max-w-(--available-width) gap-0 p-0" finalFocus={finalFocus}>
      <Command className={cn(!searchable && "[&_[data-slot=command-input-wrapper]]:sr-only")}>
        <CommandInput
          placeholder={searchable ? `Search ${list.length} machines` : "Search machines"}
          // A list this short needs no on-screen keyboard over it.
          inputMode={searchable ? undefined : "none"}
        />
        <CommandList aria-label={label}>
          <CommandEmpty>
            {machines.isPending ? "Loading machines…" : list.length ? "No machines found" : "No machines yet"}
          </CommandEmpty>
          {list.length > 0 && (
            <CommandGroup>
              {list.map((machine) => (
                <CommandItem
                  key={machine.id}
                  value={`${machine.alias} ${machine.id}`}
                  disabled={!canHostTerminal(machine)}
                  title={canHostTerminal(machine) ? undefined : `${machine.alias} is offline or can’t host terminals`}
                  className={cn(pickerOption, machine.id === current && "font-semibold")}
                  onSelect={() => onChoose(machine)}
                >
                  <MachineOptionLabel machine={machine} />
                </CommandItem>
              ))}
            </CommandGroup>
          )}
        </CommandList>
      </Command>
    </PopoverContent>
  )
}
