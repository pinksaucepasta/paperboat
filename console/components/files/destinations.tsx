"use client"

import { CaretDownIcon, XIcon } from "@phosphor-icons/react"
import { useApiQuery, useMachines, useWorkspace, type App, type Machine } from "@/lib/api"
import { appListQuery } from "@/lib/app-list"
import { useShellState } from "@/lib/use-shell-state"
import { useTimeFormat } from "@/lib/use-time-format"
import { appIconType, DeviceIcon } from "@/components/device-icon"
import { StatusDot } from "@/components/machine-status"
import { canHostTerminal } from "@/components/terminal/new-terminal"
import { Badge } from "@/components/ui/badge"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"

/** A machine can take files while it's online and its Paperboat service receives them. */
export function canReceive(machine: Machine) {
  const receive = machine.capabilities?.file_receive
  return machine.online && Boolean(receive?.configured && receive.observed)
}

/** The upload rides a terminal connection, so a machine must host terminals as well as receive files. */
export const canUpload = (machine: Machine) => canReceive(machine) && canHostTerminal(machine)

/**
 * Where files can be sent: a machine's Inbox, or a phone signed in with the app. A phone never listens, so a machine
 * holds its files until Paperboat is open on it; a phone that is closed can therefore be sent files, a machine that is
 * offline can't.
 */
export type Destination = { id: string; label: string; online: boolean; lastSeen?: string | null } & (
  | { kind: "machine"; machine: Machine }
  | { kind: "app"; app: App }
)

export const machineDestination = (machine: Machine): Destination => ({
  kind: "machine",
  id: machine.id,
  label: machine.alias,
  online: machine.online,
  lastSeen: machine.last_seen_at,
  machine,
})
export const appDestination = (app: App): Destination => ({
  kind: "app",
  id: app.id,
  label: app.label,
  online: app.online,
  lastSeen: app.last_seen_at,
  app,
})

/** Every machine and phone of the workspace, and the machines that can take an upload now. */
export function useDestinations() {
  const workspace = useWorkspace()
  const machines = useMachines(true)
  // Phones belong to the account: a team workspace has none.
  const apps = useApiQuery({ ...appListQuery(workspace?.id ?? "", ""), enabled: workspace?.kind === "personal" })
  const receiving = (apps.data?.items ?? []).filter((app) => app.capabilities.includes("file_receive"))
  return {
    all: [...(machines.data ?? []).map(machineDestination), ...receiving.map(appDestination)],
    holders: (machines.data ?? []).filter(canUpload),
    pending: machines.isPending,
  }
}

/** Why a destination can't be chosen; undefined when it can. */
function useBlocked(canHold: boolean) {
  const time = useTimeFormat()
  return (destination: Destination): string | undefined => {
    if (destination.kind === "app") return canHold ? undefined : "No machine to hold files"
    if (destination.online) return canUpload(destination.machine) ? undefined : "Can’t receive files"
    return destination.lastSeen && time.now ? `Last seen ${time.relative(destination.lastSeen)}` : "Offline"
  }
}

function DestinationIcon({ destination }: { destination: Destination }) {
  return (
    <DeviceIcon
      type={destination.kind === "app" ? appIconType(destination.app) : destination.machine.device_type}
      className="size-4"
    />
  )
}

/**
 * "To homelab ✕ Pixel 6a ✕ Add device ▾": the chosen destinations as removable chips (the last one stays), then every
 * other machine and phone in one searchable list. One that can't be sent to now is listed with the reason.
 */
export function DestinationChips({
  selected,
  rest,
  pending,
  canHold,
  onAdd,
  onRemove,
}: {
  selected: Destination[]
  rest: Destination[]
  pending: boolean
  /** Whether a machine can hold files for a phone now. */
  canHold: boolean
  onAdd: (id: string) => void
  onRemove: (id: string) => void
}) {
  const [open, setOpen] = useShellState("files/destinations.tsx:open", false)
  const blocked = useBlocked(canHold)
  const time = useTimeFormat()
  const ready = rest.filter((entry) => !blocked(entry))
  const listed = [...ready, ...rest.filter((entry) => blocked(entry))]
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-sm text-muted-foreground">
      <span>To</span>
      {selected.map((entry) => (
        <Badge
          key={entry.id}
          variant="outline"
          className="h-6 max-w-56 text-xs font-normal text-foreground"
          data-destination={entry.id}
        >
          <span className="truncate" title={entry.label}>
            {entry.label}
          </span>
          {selected.length > 1 && (
            <button
              type="button"
              aria-label={`Remove ${entry.label}`}
              onClick={() => onRemove(entry.id)}
              className="-mr-1 rounded-full text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
            >
              <XIcon />
            </button>
          )}
        </Badge>
      ))}
      {!selected.length && !rest.length && <span className="font-medium text-foreground">{pending ? "…" : "no device"}</span>}
      {rest.length > 0 && (
        <Popover open={open} onOpenChange={setOpen}>
          <PopoverTrigger
            data-choice="files-add-destination"
            className="inline-flex h-6 items-center gap-0.5 rounded-sm font-medium text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
          >
            {selected.length ? "Add device" : "Choose device"}
            <CaretDownIcon className="size-3 text-muted-foreground" />
          </PopoverTrigger>
          <PopoverContent align="start" className="w-72 max-w-(--available-width) gap-0 p-0">
            <Command>
              {rest.length > 6 && <CommandInput placeholder="Search devices" />}
              <CommandList>
                <CommandEmpty>No devices found</CommandEmpty>
                <CommandGroup>
                  {listed.map((entry) => {
                    const reason = blocked(entry)
                    const closed = entry.kind === "app" && !entry.online
                    return (
                      <CommandItem
                        key={entry.id}
                        value={entry.id}
                        keywords={[entry.label]}
                        disabled={Boolean(reason)}
                        className="[&_[data-slot=command-check]]:hidden"
                        onSelect={() => {
                          setOpen(false)
                          onAdd(entry.id)
                        }}
                      >
                        <DestinationIcon destination={entry} />
                        <span className="min-w-0 truncate" title={entry.label}>
                          {entry.label}
                        </span>
                        <StatusDot online={entry.online} letters="mixed" />
                        {(reason || closed) && (
                          <span className="ml-auto shrink-0 text-xs text-muted-foreground">
                            {reason ??
                              (entry.lastSeen && time.now ? `Last seen ${time.relative(entry.lastSeen)}` : "Offline")}
                          </span>
                        )}
                      </CommandItem>
                    )
                  })}
                </CommandGroup>
              </CommandList>
            </Command>
          </PopoverContent>
        </Popover>
      )}
    </div>
  )
}
