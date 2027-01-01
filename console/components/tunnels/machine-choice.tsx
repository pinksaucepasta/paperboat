"use client"

import { useState } from "react"
import { useMachines, type Machine } from "@/lib/api"
import type { Service } from "@/lib/services"
import { cn } from "@/lib/utils"
import { serviceType, typeLabels } from "@/components/services/service-types"
import { fieldBox, FieldValue, pickerOption } from "@/components/crumb-picker"
import { StatusDot, WithDot } from "@/components/status-dot"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/command"
import { Input } from "@/components/input"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"

/** A machine can run tunnels when it's online and its Paperboat service offers them. */
export function canTunnel(machine: Machine) {
  const host = machine.capabilities?.tunnel_host
  return machine.online && Boolean(host?.configured && host.observed)
}

/** Whether a tunnel can forward to it: an app or a device on one machine, that you reach yourself. */
export const canForwardTo = (service: Service) =>
  service.kind !== "subnet" && service.scope !== "all_machines" && service.reachable_by_you

/**
 * What a tunnel forwards to: a machine, and with `services` also the apps and devices published on it. Machines that
 * can't take part (`usable`) stay listed but dimmed, with why in their row, so a missing one never looks like a bug.
 */
export function MachineChoice({
  value,
  service,
  services,
  only,
  onChange,
  usable,
  why,
}: {
  value?: Machine
  /** The chosen service of `value`. */
  service?: { id: string; name: string }
  services?: Service[]
  /** The one machine there is to choose from; null while it is not known. */
  only?: Machine | null
  onChange: (machine: Machine, service?: Service) => void
  usable: (machine: Machine) => boolean
  /** Why an unusable machine can't take part, when it is neither offline nor missing the feature. */
  why?: (machine: Machine) => string | undefined
}) {
  const [open, setOpen] = useState(false)
  const all = useMachines(open && only === undefined)
  const machines = only === undefined ? (all.data ?? []) : only ? [only] : []
  const loading = only === undefined && all.isPending
  const reason = (machine: Machine) => why?.(machine) ?? (machine.online ? "Not supported" : "Offline")
  const pick = (machine: Machine, next?: Service) => {
    setOpen(false)
    // The same again changes nothing, above all not the port typed for it.
    if (machine.id !== value?.id || next?.id !== service?.id) onChange(machine, next)
  }
  // Two machines can each have an app of the same name.
  const chosen = service && (only === undefined && value ? `${service.name} via ${value.alias}` : service.name)
  const forwards = (services ?? []).flatMap((each) => {
    const machine = machines.find(({ id }) => id === each.machine_id)
    return machine && canForwardTo(each) ? [{ each, machine }] : []
  })
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={fieldBox}
        disabled={loading}
        aria-label={`${services ? "Forwards to" : "Machine"}: ${chosen ?? value?.alias ?? "none chosen"}`}
      >
        <FieldValue>
          <WithDot dot={value && !service && <StatusDot online={value.online} />}>
            <span className="truncate">
              {chosen ??
                value?.alias ??
                (only === null ? "The tunnel’s machine" : loading ? "Loading…" : "Choose a machine")}
            </span>
          </WithDot>
        </FieldValue>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-(--anchor-width) min-w-56 gap-0 p-0">
        <Command
          filter={(_, search, words = []) => {
            const row = words.join(" ").toLowerCase()
            return Number(
              search
                .toLowerCase()
                .trim()
                .split(/\s+/)
                .every((word) => row.includes(word)),
            )
          }}
        >
          <CommandInput placeholder={services ? "Search machines and services" : "Search machines"} />
          <CommandList>
            <CommandEmpty>{services ? "Nothing found" : "No machines"}</CommandEmpty>
            <CommandGroup heading={services && (only ? "Machine" : "Machines")}>
              {machines.map((machine) => {
                const ok = usable(machine)
                return (
                  <CommandItem
                    key={machine.id}
                    value={`machine ${machine.id}`}
                    keywords={[machine.alias]}
                    disabled={!ok}
                    className={cn(pickerOption, !ok && "text-muted-foreground")}
                    onSelect={() => pick(machine)}
                  >
                    <span className="flex min-w-0 flex-1">
                      <WithDot dot={<StatusDot online={machine.online} />}>
                        <span className="truncate-x trim-cap">{machine.alias}</span>
                      </WithDot>
                    </span>
                    {!ok && <span className="shrink-0 text-xs">{reason(machine)}</span>}
                  </CommandItem>
                )
              })}
            </CommandGroup>
            {forwards.length > 0 && (
              <CommandGroup heading="Services">
                {forwards.map(({ each, machine }) => {
                  const ok = usable(machine)
                  const type = typeLabels[serviceType(each.kind)]
                  return (
                    <CommandItem
                      key={each.id}
                      value={`service ${each.id}`}
                      keywords={[each.name, type, machine.alias]}
                      disabled={!ok}
                      className={cn(pickerOption, !ok && "text-muted-foreground")}
                      onSelect={() => pick(machine, each)}
                    >
                      <span className="truncate-x min-w-0 flex-1 trim-cap">{each.name}</span>
                      <span className="shrink-0 text-xs text-muted-foreground">
                        {ok ? (only ? type : `${type} via ${machine.alias}`) : reason(machine)}
                      </span>
                    </CommandItem>
                  )
                })}
              </CommandGroup>
            )}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}

/** Digits only, 1–65535; `value` is "" until it is a usable port. */
export function usePort(initial = "") {
  const [text, setText] = useState(initial)
  const valid = /^\d{1,5}$/.test(text) && Number(text) > 0 && Number(text) < 65536
  return { text, set: (next: string) => setText(next.replace(/\D/g, "").slice(0, 5)), value: valid ? Number(text) : 0 }
}

/** The box a port is typed in. */
export function PortInput({
  port,
  placeholder,
  invalid,
}: {
  port: ReturnType<typeof usePort>
  placeholder: string
  invalid?: boolean
}) {
  return (
    <Input
      id="tunnel-port"
      autoFocus
      inputMode="numeric"
      autoComplete="off"
      placeholder={placeholder}
      value={port.text}
      onChange={(event) => port.set(event.target.value)}
      aria-invalid={Boolean(invalid)}
      className="font-mono"
    />
  )
}
