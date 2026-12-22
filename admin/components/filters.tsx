"use client"

import { CaretDownIcon, FunnelSimpleIcon, XIcon } from "@phosphor-icons/react"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"

/*
 * The console's filter control (console/components/filters.tsx): one "Filter" button, a chip per applied filter
 * whose value changes in place and whose × removes it.
 */

/** One property a list can be narrowed by; "" is off. */
export type Filter = {
  label: string
  value: string
  onChange: (value: string) => void
  options: [string, string][]
  /** Always has a value (a period): a chip without ×, not listed in the menu. */
  required?: boolean
}

const focus = "outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
const menu = "max-h-(--available-height) w-max max-w-72 min-w-40 overflow-y-auto"

function Options({ filter }: { filter: Filter }) {
  return (
    <DropdownMenuRadioGroup value={filter.value} onValueChange={(next) => filter.onChange(String(next))}>
      {filter.options.map(([value, label]) => (
        <DropdownMenuRadioItem key={value} value={value} closeOnClick>
          <span className="min-w-0 truncate">{label}</span>
        </DropdownMenuRadioItem>
      ))}
    </DropdownMenuRadioGroup>
  )
}

/** "Filter": each property opens its values; a list with one property shows its values at once. */
export function FilterMenu({ filters }: { filters: Filter[] }) {
  const offered = filters.filter((f) => !f.required)
  if (!offered.length) return null
  return (
    <DropdownMenu>
      <DropdownMenuTrigger className={`flex h-8 shrink-0 items-center gap-1.5 rounded-md bg-surface px-2.5 text-sm text-muted-foreground transition-colors hover:text-foreground data-popup-open:text-foreground ${focus}`} data-filter-button>
        <FunnelSimpleIcon className="size-4" />
        Filter
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className={menu}>
        {offered.length === 1 ? (
          <DropdownMenuGroup>
            <DropdownMenuLabel>{offered[0].label}</DropdownMenuLabel>
            <Options filter={offered[0]} />
          </DropdownMenuGroup>
        ) : (
          offered.map((f) => (
            <DropdownMenuSub key={f.label}>
              <DropdownMenuSubTrigger>{f.label}</DropdownMenuSubTrigger>
              <DropdownMenuSubContent className={menu}>
                <Options filter={f} />
              </DropdownMenuSubContent>
            </DropdownMenuSub>
          ))
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

export function FilterChip({ filter }: { filter: Filter }) {
  const { label, value, options, onChange, required } = filter
  return (
    <span className="flex h-8 items-center rounded-md bg-surface text-sm" data-filter-chip={label}>
      <DropdownMenu>
        <DropdownMenuTrigger className={`flex h-full items-center gap-1.5 pl-2.5 hover:bg-accent ${focus} ${required ? "rounded-md pr-2.5" : "rounded-l-md pr-1.5"}`}>
          <span className="shrink-0 text-muted-foreground">{label}</span>
          <span className="max-w-48 truncate">{options.find(([v]) => v === value)?.[1] ?? value}</span>
          <CaretDownIcon className="size-3.5 shrink-0 text-muted-foreground" />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" className={menu}>
          <Options filter={filter} />
        </DropdownMenuContent>
      </DropdownMenu>
      {!required && (
        <button type="button" aria-label={`Remove ${label} filter`} onClick={() => onChange("")} className={`flex h-full items-center rounded-r-md px-2 text-muted-foreground hover:bg-accent hover:text-foreground ${focus}`}>
          <XIcon className="size-3.5" />
        </button>
      )}
    </span>
  )
}
