"use client"

import { CheckIcon, StackIcon } from "@phosphor-icons/react"
import { useMemo } from "react"
import { useDebounced } from "@/hooks/use-debounced"
import { machineListQuery } from "@/lib/machine-list"
import { machineSearchQuery, useApiQuery, useMachine, useWorkspace, type Machine } from "@/lib/api"
import { isPhone } from "@/lib/phones"
import { recentMachines, rememberMachine } from "@/lib/recent-machines"
import { cn } from "@/lib/utils"
import { CrumbPickerTrigger, FieldPickerTrigger, pickerOption } from "@/components/crumb-picker"
import { MachineOptionLabel } from "@/components/machine-status"
import { StatusDot } from "@/components/status-dot"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
} from "@/components/command"
import { Popover, PopoverContent } from "@/components/ui/popover"
import { Skeleton } from "@/components/ui/skeleton"
import { useShellState } from "@/lib/use-shell-state"

type Props = {
  value: string | null
  onChange: (machineId: string | null) => void
  /** Offer "All machines"; otherwise a machine must be chosen. */
  allowAll?: boolean
  /** In a form or dialog: a full-width field instead of a breadcrumb. */
  field?: boolean
}

/** Without a search the picker shows a short list; typing searches every machine on the server. */
const suggestionLimit = 6

export function MachinePicker({ value, onChange, allowAll = false, field = false }: Props) {
  const [open, setOpen] = useShellState("machine-picker.tsx:open", false)
  const [search, setSearch] = useShellState("machine-picker.tsx:search", "")
  const query = useDebounced(search.trim(), 200)
  const workspace = useWorkspace()
  // Without a search: the first page in name order (revoked left out by the server), not every machine.
  const page = useApiQuery({ ...machineListQuery(workspace?.id ?? "", "", {}, 1), enabled: open && Boolean(workspace) })
  const { data: selected, isPending } = useMachine(value)
  const results = useApiQuery({
    ...machineSearchQuery(workspace?.id ?? "", query),
    enabled: open && Boolean(workspace) && query.length > 0,
    placeholderData: (previous) => previous,
  })

  const suggestions = useMemo(
    () =>
      page.data
        ? suggest(
            page.data.items.filter((machine) => !isPhone(machine)),
            value,
            workspace ? recentMachines(workspace.id) : [],
          )
        : [],
    // Recents are read when the list opens; they only change by choosing here.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [page.data, value, workspace, open],
  )

  if (value && isPending) return <Skeleton className={field ? "h-7 w-full" : "my-1.5 h-4 w-28"} />

  const searching = query.length > 0
  const machines = searching ? (results.data?.items ?? []) : suggestions
  const total = page.data?.total ?? 0

  const Trigger = field ? FieldPickerTrigger : CrumbPickerTrigger

  const choose = (id: string | null) => {
    setOpen(false)
    setSearch("")
    if (id && workspace) rememberMachine(workspace.id, id)
    if (id !== value) onChange(id)
  }

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next)
        if (!next) setSearch("")
      }}
    >
      <Trigger>
        {selected ? (
          <>
            <span className={cn("truncate-x min-w-0 text-foreground trim-cap", !field && "max-w-48")}>
              {selected.alias}
            </span>
            {/* On a phone the name needs the room, and the page says whether it is online. */}
            <StatusDot online={selected.online} letters="small" className="max-sm:hidden" />
          </>
        ) : (
          // A phone's header has no room for the second word; the page's name beside it says the rest.
          <span className={cn("trim-cap", field && "text-muted-foreground")}>
            {allowAll ? "All" : "Choose"}
            <span className={cn(!field && "max-sm:sr-only")}> {allowAll ? "machines" : "machine"}</span>
          </span>
        )}
      </Trigger>
      <PopoverContent
        align="start"
        className={cn("max-w-(--available-width) gap-0 p-0", field ? "w-(--anchor-width)" : "w-80")}
      >
        <Command shouldFilter={false} defaultValue={value ?? (allowAll ? "all" : undefined)}>
          <CommandInput
            placeholder={total > suggestionLimit ? `Search ${total} machines` : "Search machines"}
            value={search}
            onValueChange={setSearch}
          />
          <CommandList>
            <CommandEmpty>{searching && results.isFetching ? "Searching…" : "No machines found"}</CommandEmpty>
            {allowAll && !searching && (
              <>
                <CommandGroup>
                  <CommandItem value="all" className={pickerOption} onSelect={() => choose(null)}>
                    <StackIcon className="text-muted-foreground" />
                    <span className="flex-1">All machines</span>
                    <CheckIcon weight="bold" className={cn("size-3.5 text-primary", value && "hidden")} />
                  </CommandItem>
                </CommandGroup>
                <CommandSeparator className="my-0 bg-divider" />
              </>
            )}
            {machines.length > 0 && (
              <CommandGroup>
                {machines.map((machine) => (
                  <MachineOption
                    key={machine.id}
                    machine={machine}
                    current={machine.id === value}
                    onSelect={() => choose(machine.id)}
                  />
                ))}
              </CommandGroup>
            )}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}

function MachineOption({ machine, current, onSelect }: { machine: Machine; current: boolean; onSelect: () => void }) {
  return (
    <CommandItem value={machine.id} className={cn(pickerOption, current && "font-semibold")} onSelect={onSelect}>
      <MachineOptionLabel machine={machine} />
    </CommandItem>
  )
}

/** Current first, then recently picked, then online, then the rest, capped. */
function suggest(machines: Machine[], current: string | null, recent: string[]): Machine[] {
  const rank = (machine: Machine) =>
    machine.id === current ? 0 : recent.includes(machine.id) ? 1 + recent.indexOf(machine.id) : machine.online ? 10 : 20
  return [...machines].sort((a, b) => rank(a) - rank(b) || a.alias.localeCompare(b.alias)).slice(0, suggestionLimit)
}
