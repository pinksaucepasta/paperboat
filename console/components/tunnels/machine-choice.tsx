"use client"

import { useState } from "react"
import { useMachines, type Machine } from "@/lib/api"
import { cn } from "@/lib/utils"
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

/**
 * The machine field in New tunnel. Machines that can't take part (`usable`) stay
 * listed but dimmed, with why in their row, so a missing machine never looks like a bug.
 */
export function MachineChoice({
  value,
  onChange,
  usable,
  why,
}: {
  value?: Machine
  onChange: (machine: Machine) => void
  usable: (machine: Machine) => boolean
  /** Why an unusable machine can't take part, when it is neither offline nor missing the feature. */
  why?: (machine: Machine) => string | undefined
}) {
  const [open, setOpen] = useState(false)
  const machines = useMachines(open)
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={fieldBox}
        disabled={machines.isPending}
        aria-label={`Machine: ${value?.alias ?? "none chosen"}`}
      >
        <FieldValue>
          <WithDot dot={value && <StatusDot online={value.online} />}>
            <span className="truncate">{value?.alias ?? (machines.isPending ? "Loading…" : "Choose a machine")}</span>
          </WithDot>
        </FieldValue>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-(--anchor-width) min-w-56 gap-0 p-0">
        <Command>
          <CommandInput placeholder="Search machines" />
          <CommandList>
            <CommandEmpty>No machines</CommandEmpty>
            <CommandGroup>
              {(machines.data ?? []).map((machine) => {
                const ok = usable(machine)
                return (
                  <CommandItem
                    key={machine.id}
                    value={machine.alias}
                    disabled={!ok}
                    className={cn(pickerOption, !ok && "text-muted-foreground")}
                    onSelect={() => {
                      onChange(machine)
                      setOpen(false)
                    }}
                  >
                    <span className="flex min-w-0 flex-1">
                      <WithDot dot={<StatusDot online={machine.online} />}>
                        <span className="truncate-x trim-cap">{machine.alias}</span>
                      </WithDot>
                    </span>
                    {!ok && (
                      <span className="shrink-0 text-xs">
                        {why?.(machine) ?? (machine.online ? "Not supported" : "Offline")}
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
