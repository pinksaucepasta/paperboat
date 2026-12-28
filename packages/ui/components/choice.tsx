"use client"

import { CaretDownIcon } from "@phosphor-icons/react"
import { fieldBox, FieldValue } from "@/components/crumb-picker"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/dropdown-menu"
import { StatusDot, WithDot } from "@/components/status-dot"
import { cn } from "@/lib/utils"
import { useShellState } from "@/lib/use-shell-state"

export type Option = {
  value: string
  label: string
  detail?: string
  disabled?: boolean
  /** Shown as a dot. */ online?: boolean
}

/**
 * One choice from a short radio menu. In a form or dialog it is a `field`: boxed like the inputs beside it, under its
 * FieldLabel. Without it, it is a value in a page's own line, with a caret.
 */
export function Choice({
  name,
  label,
  value,
  options,
  onChange,
  min = 2,
  title,
  field,
  disabled,
  last,
}: {
  /** Names this menu among those on a page: an open menu survives the static shell → server page swap. */
  name: string
  /** The value as shown; the chosen option's label otherwise. */
  label?: string
  value: string
  options: Option[]
  onChange: (value: string) => void
  /** Fewest options that make it a menu; below it, a plain label. */
  min?: number
  /** What is chosen, such as "Who can open it": announced before the value. */
  title?: string
  /** Boxed, for a form or dialog. */
  field?: boolean
  disabled?: boolean
  /** A row below the options, such as what an upgrade adds. */
  last?: React.ReactNode
}) {
  const [open, setOpen] = useShellState(`choice.tsx:open:${name}`, false)
  const picked = options.find((option) => option.value === value)
  const shown = label ?? picked?.label
  const spoken = title && `${title}: ${shown}`
  const off = disabled || options.length < min
  return (
    <DropdownMenu open={open} onOpenChange={setOpen}>
      {field ? (
        <DropdownMenuTrigger render={fieldBox} disabled={off} aria-label={spoken}>
          <FieldValue>
            <WithDot capitals dot={picked?.online !== undefined && <StatusDot online={picked.online} />}>
              <span className="truncate">{shown}</span>
            </WithDot>
          </FieldValue>
        </DropdownMenuTrigger>
      ) : (
        <DropdownMenuTrigger
          disabled={off}
          aria-label={spoken}
          className="inline-flex items-center gap-1 rounded-sm text-left font-medium text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/30 disabled:pointer-events-none"
        >
          {shown}
          {options.length >= min && <CaretDownIcon className="size-3 shrink-0 text-muted-foreground" />}
        </DropdownMenuTrigger>
      )}
      <DropdownMenuContent
        align="start"
        className={cn(field ? options.some((option) => option.detail) && "min-w-64" : "w-max max-w-80 min-w-40")}
      >
        <DropdownMenuRadioGroup value={value} onValueChange={onChange}>
          {options.map((option) => (
            <DropdownMenuRadioItem key={option.value} value={option.value} disabled={option.disabled} closeOnClick>
              <ChoiceText {...option} />
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
        {last}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/** An option's name and, where the name leaves something open, one short muted line. */
export function ChoiceText({ label, detail, online }: { label: string; detail?: string; online?: boolean }) {
  return (
    <span className="flex min-w-0 flex-1 flex-col">
      <WithDot capitals dot={online !== undefined && <StatusDot online={online} />}>
        <span className="truncate" title={label}>
          {label}
        </span>
      </WithDot>
      {detail && <span className="text-muted-foreground">{detail}</span>}
    </span>
  )
}
