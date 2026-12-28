"use client"

import { HoverTip } from "@/components/hover-tip"
import { StatusDot, type Letters } from "@/components/status-dot"
import type { Machine } from "@/lib/api"
import { useTimeFormat } from "@/lib/use-time-format"
import { computerTitle } from "@/lib/machine-addresses"

/** A machine in a picker or the palette: name and dot on the left (a long name truncates), its address on the right. */
export function MachineOptionLabel({ machine }: { machine: Machine }) {
  return (
    <>
      <span className="flex min-w-0 flex-1 items-center gap-2" title={machine.alias}>
        <span className="truncate-x trim-cap">{machine.alias}</span>
        <StatusDot online={machine.online} letters="small" />
      </span>
      {machine.assigned_ip && (
        <span title={computerTitle} className="shrink-0 font-mono text-xs font-normal text-muted-foreground">
          {machine.assigned_ip}
        </span>
      )}
    </>
  )
}

/**
 * What a person needs to know about reachability, in the words Tailscale users expect. "Last seen"
 * needs the clock, so it waits for hydration (until then: Offline).
 */
function useMachineStatusLabel(machine: Machine): string {
  const time = useTimeFormat()
  if (machine.state === "revoked") return "Revoked"
  if (machine.state === "pending") return "Pending approval"
  if (machine.online) return "Connected"
  return machine.last_seen_at && time.now ? `Last seen ${time.relative(machine.last_seen_at)}` : "Offline"
}

export function machineVersion(machine: Machine): string | undefined {
  const versions = machine.runtime_versions ?? {}
  return versions.paperboatd ?? versions.pb ?? Object.values(versions)[0]
}

/** The dot beside a machine name; hovering it says when the machine was last seen. */
export function MachineDot({
  machine,
  // A computer's name is lower case; a phone's is as typed, and the dot sits by its capital.
  letters = machine.app && !/^[a-z]/.test(machine.alias) ? undefined : "small",
  className,
}: {
  machine: Machine
  letters?: Letters
  className?: string
}) {
  const label = useMachineStatusLabel(machine)
  const time = useTimeFormat()
  return (
    <HoverTip
      label={label}
      trigger={<span />}
      className={className}
      content={<StatusDot online={machine.online} letters={letters} />}
    >
      <span>{label}</span>
      {!machine.app && !machine.online && machine.last_seen_at && (
        <span className="opacity-70">{time.dateTime(machine.last_seen_at)}</span>
      )}
    </HoverTip>
  )
}
