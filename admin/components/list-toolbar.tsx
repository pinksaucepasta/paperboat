"use client"

import { MagnifyingGlassIcon, XIcon } from "@phosphor-icons/react"
import { useEffect, useState } from "react"
import { FilterChip, FilterMenu, type Filter } from "@/components/filters"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { useDebounced } from "@/hooks/use-debounced"
import { cn } from "@/lib/utils"

type Search = { value: string; onChange: (v: string) => void; placeholder: string; label: string }

/** A search box that reports the typed text after a short pause, so each keystroke is not a request. */
export function SearchBox({ value, onChange, placeholder, label }: Search) {
  const [text, setText] = useState(value)
  const debounced = useDebounced(text, 300)
  useEffect(() => {
    if (debounced.trim() !== value) onChange(debounced.trim())
    // Only typing reports: a value changed from outside (the URL) is not written back.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [debounced])
  return (
    <InputGroup className="h-8 w-full border-transparent bg-surface dark:bg-surface">
      <InputGroupAddon>
        <MagnifyingGlassIcon className="size-4" />
      </InputGroupAddon>
      <InputGroupInput aria-label={label} className="md:text-sm" placeholder={placeholder} value={text} onChange={(e) => setText(e.target.value)} spellCheck={false} />
      {text && (
        <InputGroupAddon align="inline-end">
          <button type="button" aria-label="Clear search" onClick={() => setText("")} className="rounded-sm text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30">
            <XIcon className="size-3.5" />
          </button>
        </InputGroupAddon>
      )}
    </InputGroup>
  )
}

/**
 * The row above every list (console/DESIGN.md "Tabs and filters"): search, Filter, and the list's actions on the
 * right; applied filters are chips on the line below. On a phone the search takes its own line when there is more
 * than one control beside it.
 */
export function ListToolbar({ search, filters = [], children }: { search?: Search; filters?: Filter[]; children?: React.ReactNode }) {
  const applied = filters.filter((f) => f.value)
  const menu = filters.some((f) => !f.required)
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        {search && (
          <div className={cn("sm:w-auto sm:max-w-sm sm:flex-1", menu && children ? "w-full" : "min-w-0 flex-1")}>
            <SearchBox {...search} />
          </div>
        )}
        {menu && <FilterMenu filters={filters} />}
        {children && <div className="ml-auto flex shrink-0 flex-wrap items-center gap-2">{children}</div>}
      </div>
      {applied.length > 0 && (
        <div className="flex flex-wrap items-center gap-2" data-applied-filters>
          {applied.map((f) => (
            <FilterChip key={f.label} filter={f} />
          ))}
        </div>
      )}
    </div>
  )
}
