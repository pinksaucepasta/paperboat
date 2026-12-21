"use client"

import { CaretDownIcon } from "@phosphor-icons/react"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { DeviceIcon } from "@/components/device-icon"
import { automaticLabel, DEVICE_KINDS, DEVICE_LOGOS, deviceLabel } from "@/lib/device-type"

const AUTOMATIC = "automatic"

/** The device type choice: Automatic (the daemon's pick) first, then the device kinds, then the operating-system logos. */
export function DeviceTypePicker({
  id,
  value,
  detected,
  onChange,
  disabled,
  compact,
}: {
  id?: string
  /** The chosen type id; "" is Automatic. */
  value: string
  detected: string
  onChange: (value: string) => void
  disabled?: boolean
  /** An icon-only trigger, for the title's in-place editor. */
  compact?: boolean
}) {
  const shown = value || detected
  const item = (id: string, label: string, icon = id) => (
    <DropdownMenuRadioItem key={id} value={id}>
      <DeviceIcon type={icon} />
      {label}
    </DropdownMenuRadioItem>
  )
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        disabled={disabled}
        render={
          compact ? (
            <Button type="button" variant="ghost" size="icon-sm" aria-label="Device type" />
          ) : (
            <Button id={id} type="button" variant="outline" className="w-full justify-start" aria-label="Device type" />
          )
        }
      >
        <DeviceIcon type={shown} />
        {!compact && (
          <>
            <span className="min-w-0 flex-1 truncate text-left">
              {value ? deviceLabel(value) : automaticLabel(detected)}
            </span>
            <CaretDownIcon className="size-3 text-muted-foreground" />
          </>
        )}
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="w-max min-w-56">
        <DropdownMenuRadioGroup
          value={value || AUTOMATIC}
          onValueChange={(next) => onChange(next === AUTOMATIC ? "" : next)}
        >
          {item(AUTOMATIC, automaticLabel(detected), detected)}
          <DropdownMenuSeparator />
          {DEVICE_KINDS.map((kind) => item(kind.id, kind.label))}
          <DropdownMenuSeparator />
          <DropdownMenuGroup>
            <DropdownMenuLabel>Operating system</DropdownMenuLabel>
            {DEVICE_LOGOS.map((logo) => item(logo.id, logo.label))}
          </DropdownMenuGroup>
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
