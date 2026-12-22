"use client"

import { CaretDownIcon, FunnelSimpleIcon, XIcon } from "@phosphor-icons/react"
import { useShellState } from "@/lib/use-shell-state"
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

/** One property a list can be narrowed by. */
export type ListFilter = {
  key: string
  /** "Status", "Time": the menu's entry and the chip's muted name. */
  label: string
  /** The applied value; undefined when the filter is off. */
  value?: string
  /** The option that is in force while the filter is off, marked in its menu (a list that starts on Live). */
  initial?: string
  /** What the chip says for a value that is not one of the options. */
  valueLabel?: string
  /** Value → what it is called. With none the filter is not offered in the menu, only shown while applied. */
  options: Record<string, string>
  /** Called with undefined when the filter is removed. */
  onChange: (value: string | undefined) => void
  /** Always has a value (a period): shown as a chip without ×, not listed in the menu. */
  required?: boolean
  /** Controls that belong to the applied value, after its chip (a custom range's dates). */
  extra?: React.ReactNode
}

const focus = "outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
const menu = "max-h-(--available-height) w-max max-w-72 min-w-40 overflow-y-auto"

function Options({ filter }: { filter: ListFilter }) {
  return (
    <DropdownMenuRadioGroup value={filter.value ?? filter.initial ?? ""} onValueChange={(next) => filter.onChange(String(next))}>
      {Object.entries(filter.options).map(([value, label]) => (
        <DropdownMenuRadioItem key={value} value={value} closeOnClick>
          <span className="min-w-0 truncate">{label}</span>
        </DropdownMenuRadioItem>
      ))}
    </DropdownMenuRadioGroup>
  )
}

/** "Filter": each property opens its values; a list with one property shows its values at once. */
export function FilterMenu({ filters }: { filters: ListFilter[] }) {
  const offered = filters.filter((filter) => !filter.required && Object.keys(filter.options).length > 0)
  const [open, setOpen] = useShellState(`filters.tsx:open:${offered.map((filter) => filter.key).join()}`, false)
  if (!offered.length) return null
  return (
    <DropdownMenu open={open} onOpenChange={setOpen}>
      <DropdownMenuTrigger
        className={`flex h-8 shrink-0 items-center gap-1.5 rounded-md bg-surface px-2.5 text-sm text-muted-foreground transition-colors hover:text-foreground data-popup-open:text-foreground ${focus}`}
      >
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
          offered.map((filter) => (
            <DropdownMenuSub key={filter.key}>
              <DropdownMenuSubTrigger>{filter.label}</DropdownMenuSubTrigger>
              <DropdownMenuSubContent className={menu}>
                <Options filter={filter} />
              </DropdownMenuSubContent>
            </DropdownMenuSub>
          ))
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/** One applied filter: its value changes in place, × removes it. */
export function FilterChip({ filter }: { filter: ListFilter }) {
  const { key, label, value = "", valueLabel, options, onChange, required, extra } = filter
  const text = (
    <>
      <span className="shrink-0 text-muted-foreground">{label}</span>
      <span className="max-w-48 truncate">{options[value] ?? valueLabel ?? value}</span>
    </>
  )
  return (
    <>
      <span className="flex h-8 items-center rounded-md bg-surface text-sm" data-filter={key} data-filter-value={value}>
        {Object.keys(options).length > 0 ? (
          <DropdownMenu>
            <DropdownMenuTrigger
              className={`flex h-full items-center gap-1.5 pl-2.5 hover:bg-accent ${focus} ${required ? "rounded-md pr-2.5" : "rounded-l-md pr-1.5"}`}
            >
              {text}
              <CaretDownIcon className="size-3.5 shrink-0 text-muted-foreground" />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start" className={menu}>
              <Options filter={filter} />
            </DropdownMenuContent>
          </DropdownMenu>
        ) : (
          <span className="flex items-center gap-1.5 pr-1 pl-2.5">{text}</span>
        )}
        {!required && (
          <button
            type="button"
            aria-label={`Remove ${label} filter`}
            onClick={() => onChange(undefined)}
            className={`flex h-full items-center rounded-r-md px-2 text-muted-foreground hover:bg-accent hover:text-foreground ${focus}`}
          >
            <XIcon className="size-3.5" />
          </button>
        )}
      </span>
      {extra}
    </>
  )
}
