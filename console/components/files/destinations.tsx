"use client"

import { CaretDownIcon, PlusIcon, XIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { meQuery, useApiQuery, useMachines, usePhones, useWorkspace, type Machine } from "@/lib/api"
import type { PhoneMachine } from "@/lib/phones"
import { teamMachineCarries } from "@/lib/files"
import { tagsLive } from "@/lib/policy"
import { narrowed, tagsOf } from "@/lib/send-many"
import { useShellState } from "@/lib/use-shell-state"
import { useTimeFormat } from "@/lib/use-time-format"
import { useIsMobile } from "@/hooks/use-mobile"
import { DeviceIcon } from "@/components/device-icon"
import { tagLabel } from "@/components/machine-tags"
import { StatusDot, WithDot } from "@/components/status-dot"
import { canHostTerminal } from "@/components/terminal/new-terminal"
import { Badge } from "@/components/ui/badge"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { TextButton } from "@/components/text-button"

/** A machine can take files while it's online and its Paperboat service receives them. */
export function canReceive(machine: Machine) {
  const receive = machine.capabilities?.file_receive
  return machine.online && Boolean(receive?.configured && receive.observed)
}

/** The upload rides a terminal connection, so a machine must host terminals as well as receive files. */
export const canUpload = (machine: Machine) => canReceive(machine) && canHostTerminal(machine)

/**
 * Where files can be sent: a machine's Inbox, or a phone signed in with the app. A phone never listens, so a machine
 * holds its files until Paperboat is open on it. Files for a computer that is offline wait too, in storage or on a
 * machine, and one of the person's own machines (a carrier) has to send them.
 */
export type Destination = { id: string; label: string; online: boolean; lastSeen?: string | null } & (
  { kind: "machine"; machine: Machine } | { kind: "phone"; machine: PhoneMachine }
)

const entry = (machine: Machine) => ({
  id: machine.id,
  label: machine.alias,
  online: machine.online,
  lastSeen: machine.last_seen_at,
})
export const machineDestination = (machine: Machine): Destination => ({ kind: "machine", ...entry(machine), machine })
export const phoneDestination = (phone: PhoneMachine): Destination => ({
  kind: "phone",
  ...entry(phone),
  machine: phone,
})

/** A computer that takes no files now: offline, or its Paperboat is starting. They wait for it. */
export const takesLater = (entry: Destination) => entry.kind === "machine" && !canReceive(entry.machine)

/** What such a computer is now, and what it is when its files arrive. */
export const awayText = (entry: Destination) =>
  entry.online ? `Paperboat is starting on ${entry.label}` : `${entry.label} is offline`
export const backText = (entry: Destination) => `${entry.label} is ${entry.online ? "ready" : "back"}`

/** Every machine and phone of the workspace, the machines that can take an upload now, and those of them that can
 * send it on to a computer in the person's name: their own first, then the team's they manage. */
export function useDestinations() {
  const workspace = useWorkspace()
  const machines = useMachines(true)
  // Phones belong to the account: a team workspace has none.
  const phones = usePhones(workspace?.kind === "personal")
  const me = useApiQuery(meQuery).data
  const holders = (machines.data ?? []).filter(canUpload)
  const own = holders.filter((machine) => !machine.owner_team_id && machine.owner_account === me?.id)
  const managed = holders.filter((machine) => machine.owner_team_id && machine.can_manage)
  return {
    all: [...(machines.data ?? []).map(machineDestination), ...(phones.data ?? []).map(phoneDestination)],
    holders,
    carriersFor: (target: Destination) => (teamMachineCarries(target.machine, me?.id) ? [...own, ...managed] : own),
    pending: machines.isPending,
  }
}

/** Why a destination can't be chosen; undefined when it can. */
function useBlocked(canHold: boolean, canCarry: (destination: Destination) => boolean) {
  const time = useTimeFormat()
  return (destination: Destination): string | undefined => {
    if (destination.kind === "phone") return canHold ? undefined : "No machine to hold files"
    if (!takesLater(destination)) return canUpload(destination.machine) ? undefined : "Can’t receive files"
    if (!destination.machine.capabilities?.file_receive?.configured) return "Can’t receive files"
    if (canCarry(destination)) return
    if (destination.online) return "Paperboat is starting"
    return destination.lastSeen && time.now ? `Last seen ${time.relative(destination.lastSeen)}` : "Offline"
  }
}

/** The machines a send can go to: tags and the search narrow the list, "Add all" takes what is left of it. It stays open,
 * so "ci or web" is ci, Add all, web instead, Add all. */
function DestinationPicker({
  rest,
  blocked,
  onAdd,
}: {
  rest: Destination[]
  blocked: (destination: Destination) => string | undefined
  onAdd: (ids: string[]) => void
}) {
  const time = useTimeFormat()
  const [search, setSearch] = useState("")
  const [on, setOn] = useState<string[]>([])
  const entries = rest.map((entry) => ({ entry, id: entry.id, label: entry.label, tags: entry.machine.tags }))
  // A tag that is on stays while its last machine was just added, so it can be taken off.
  const tags = tagsLive ? [...new Set([...tagsOf(entries), ...on])].sort() : []
  const shown = narrowed(entries, on, search).map(({ entry }) => entry)
  const ready = shown.filter((entry) => !blocked(entry))
  const listed = [...ready, ...shown.filter((entry) => blocked(entry))]
  return (
    <Command shouldFilter={false} data-destination-picker>
      <CommandInput placeholder="Search machines" value={search} onValueChange={setSearch} />
      {tags.length > 0 && (
        <div role="group" aria-label="Tags" className="flex max-h-24 flex-wrap gap-1 overflow-y-auto px-2.5 pt-2 pb-1">
          {tags.map((tag) => {
            const pressed = on.includes(tag)
            return (
              <Badge
                key={tag}
                variant={pressed ? "default" : "outline"}
                className="h-6 max-w-full cursor-pointer text-xs font-normal"
                render={
                  <button
                    type="button"
                    aria-pressed={pressed}
                    onClick={() => setOn(pressed ? on.filter((one) => one !== tag) : [...on, tag])}
                    // The list takes Enter; on a tag it belongs to the tag.
                    onKeyDown={(event) => event.key === "Enter" && event.stopPropagation()}
                  />
                }
              >
                <span className="truncate">{tagLabel(tag)}</span>
              </Badge>
            )
          })}
        </div>
      )}
      <CommandList>
        <CommandEmpty>No machines found</CommandEmpty>
        <CommandGroup>
          {ready.length > 1 && (
            <CommandItem
              value="add-all"
              className="font-medium [&>svg:last-child]:hidden"
              onSelect={() => onAdd(ready.map((entry) => entry.id))}
            >
              <PlusIcon className="size-4" />
              Add all {ready.length}
            </CommandItem>
          )}
          {listed.map((entry) => {
            const reason = blocked(entry)
            return (
              <CommandItem
                key={entry.id}
                value={entry.id}
                disabled={Boolean(reason)}
                className="[&>svg:last-child]:hidden"
                onSelect={() => onAdd([entry.id])}
              >
                <DeviceIcon type={entry.machine.device_type} className="size-4" />
                <WithDot
                  capitals={shown.some((each) => each.kind === "phone")}
                  dot={<StatusDot online={entry.online} />}
                >
                  <span className="min-w-0 truncate" title={entry.label}>
                    {entry.label}
                  </span>
                </WithDot>
                {(reason || !entry.online || takesLater(entry)) && (
                  <span className="ml-auto shrink-0 text-xs text-muted-foreground">
                    {reason ??
                      (entry.online
                        ? "Paperboat is starting"
                        : entry.lastSeen && time.now
                          ? `Last seen ${time.relative(entry.lastSeen)}`
                          : "Offline")}
                  </span>
                )}
              </CommandItem>
            )
          })}
        </CommandGroup>
      </CommandList>
    </Command>
  )
}

/**
 * "To homelab ✕ Pixel 6a ✕ Add machine ▾": the chosen destinations as removable chips (the last one stays), then every
 * other machine and phone in one searchable list. One that can't be sent to now is listed with the reason.
 */
export function DestinationChips({
  selected,
  rest,
  pending,
  canHold,
  canCarry,
  onAdd,
  onRemove,
}: {
  selected: Destination[]
  rest: Destination[]
  pending: boolean
  /** Whether a machine can hold files for a phone now. */
  canHold: boolean
  /** Whether one of the person's machines can send to this computer, which takes files later. */
  canCarry: (destination: Destination) => boolean
  onAdd: (ids: string[]) => void
  onRemove: (id: string) => void
}) {
  const [open, setOpen] = useShellState("files/destinations.tsx:open", false)
  const blocked = useBlocked(canHold, canCarry)
  const narrow = useIsMobile()
  const add = (ids: string[]) => {
    if (ids.length === rest.length) setOpen(false)
    onAdd(ids)
  }
  const trigger = {
    "data-choice": "files-add-destination",
    className:
      "inline-flex h-6 items-center gap-0.5 rounded-sm font-medium text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/30",
    children: (
      <>
        {selected.length ? "Add machine" : "Choose machine"}
        <CaretDownIcon className="size-3 text-muted-foreground" />
      </>
    ),
  }
  const picker = <DestinationPicker rest={rest} blocked={blocked} onAdd={add} />
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-sm text-muted-foreground">
      <span>To</span>
      <div className={selected.length > 12 ? "flex max-h-32 w-full flex-wrap gap-1.5 overflow-y-auto" : "contents"}>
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
              <TextButton
                aria-label={`Remove ${entry.label}`}
                onClick={() => onRemove(entry.id)}
                className="-mr-1 rounded-full text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
              >
                <XIcon className="size-[1em]" />
              </TextButton>
            )}
          </Badge>
        ))}
      </div>
      {!selected.length && !rest.length && (
        <span className="font-medium text-foreground">{pending ? "…" : "no machine"}</span>
      )}
      {rest.length > 0 &&
        (narrow ? (
          // Part of the page: over it, it would cover Send.
          <>
            <button type="button" aria-expanded={open} onClick={() => setOpen(!open)} {...trigger} />
            {open && (
              <div
                className="w-full overflow-hidden rounded-lg text-popover-foreground ring-1 ring-foreground/10 [&_[data-slot=command-list]]:max-h-48"
                onKeyDown={(event) => {
                  if (event.key !== "Escape") return
                  event.stopPropagation()
                  setOpen(false)
                }}
              >
                {picker}
              </div>
            )}
          </>
        ) : (
          <Popover open={open} onOpenChange={setOpen}>
            <PopoverTrigger {...trigger} />
            <PopoverContent align="start" className="w-72 max-w-(--available-width) gap-0 p-0">
              {picker}
            </PopoverContent>
          </Popover>
        ))}
    </div>
  )
}
