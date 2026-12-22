"use client"

import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"
import type { Machine } from "@/lib/api"
import { useTimeFormat } from "@/lib/use-time-format"

/** A machine in a picker or the palette: name and dot on the left (a long name truncates), its address on the right. */
export function MachineOptionLabel({ machine }: { machine: Machine }) {
  return (
    <>
      <span className="flex min-w-0 flex-1 items-center gap-2" title={machine.alias}>
        <span className="truncate-x trim-cap">{machine.alias}</span>
        <StatusDot online={machine.online} letters="small" />
      </span>
      {machine.assigned_ip && (
        <span className="shrink-0 font-mono text-xs font-normal text-muted-foreground">{machine.assigned_ip}</span>
      )}
    </>
  )
}

/** What a dot sits beside: a name in lowercase (every machine's), a list with names of both kinds, or, left out, a capital. */
export type Letters = "small" | "mixed"

/** Green when online, amber when `warn` (partly working), grey otherwise. */
export function StatusDot({
  online,
  warn,
  letters,
  className,
}: {
  online: boolean
  warn?: boolean
  letters?: Letters
  className?: string
}) {
  return (
    <span
      aria-hidden
      className={cn(
        "inline-block size-2 shrink-0 rounded-full",
        letters === "small" && "dot-small-letters",
        letters === "mixed" && "dot-mixed-letters",
        online ? "bg-success" : warn ? "bg-warning" : "bg-muted-foreground/35",
        className,
      )}
    />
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
  letters = "small",
  className,
}: {
  machine: Machine
  letters?: Letters
  className?: string
}) {
  const label = useMachineStatusLabel(machine)
  const time = useTimeFormat()
  return (
    <Tooltip>
      <TooltipTrigger
        render={<span className={cn("relative z-10 -m-1.5 inline-flex p-1.5", className)} />}
        aria-label={label}
      >
        <StatusDot online={machine.online} letters={letters} />
      </TooltipTrigger>
      <TooltipContent side="top" className="flex-col items-start gap-0.5">
        <span>{label}</span>
        {!machine.online && machine.last_seen_at && (
          <span className="opacity-70">{time.dateTime(machine.last_seen_at)}</span>
        )}
      </TooltipContent>
    </Tooltip>
  )
}
