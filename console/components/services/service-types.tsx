"use client"

import { AppWindowIcon, DesktopIcon, ShareNetworkIcon, SignpostIcon, type Icon } from "@phosphor-icons/react"
import type { ServiceKind } from "@/lib/services"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"

/** What the Services table lists: the server's three kinds of service, and the machines offered as exit nodes. */
export type ServiceType = ServiceKind | "exit"

/** One name and icon for each, in the table, its filter, the dialog and the panels. */
export const serviceTypes: Record<ServiceType, { label: string; icon: Icon }> = {
  port: { label: "App", icon: AppWindowIcon },
  host: { label: "Device", icon: DesktopIcon },
  subnet: { label: "Network", icon: ShareNetworkIcon },
  exit: { label: "Exit node", icon: SignpostIcon },
}

export const typeLabels = Object.fromEntries(
  Object.entries(serviceTypes).map(([type, { label }]) => [type, label]),
) as Record<ServiceType, string>

/** One choice of a few, the whole width (DESIGN.md: a choice inside a form). */
export function Segmented<T extends string>({
  label,
  value,
  options,
  onChange,
}: {
  label: string
  value: T
  options: Record<T, string>
  onChange: (value: T) => void
}) {
  return (
    <ToggleGroup
      aria-label={label}
      value={[value]}
      onValueChange={(next) => next[0] && onChange(next[0] as T)}
      variant="segmented"
    >
      {(Object.keys(options) as T[]).map((option) => (
        <ToggleGroupItem key={option} value={option}>
          {options[option]}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  )
}
