"use client"

import { cn } from "@/lib/utils"
import { CrumbPickerTrigger, FieldPickerTrigger, headerPanel } from "@/components/crumb-picker"
import { Command, CommandEmpty, CommandInput, CommandList } from "@/components/command"
import { Popover, PopoverContent } from "@/components/ui/popover"

/** The body of every picker with a search: the trigger, and a popover with the search field over the rows. */
export function SearchPicker({
  open,
  onOpenChange,
  search,
  onSearch,
  field = false,
  trigger,
  placeholder,
  empty,
  current,
  serverSearch = false,
  children,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  search: string
  onSearch: (search: string) => void
  /** In a form or dialog: a full-width field instead of a breadcrumb. */
  field?: boolean
  /** What the closed picker reads. */
  trigger: React.ReactNode
  placeholder: string
  /** What shows when no row is left. */
  empty: string
  /** The row the keyboard starts on. */
  current?: string
  /** The rows already answer the search; otherwise they are filtered here. */
  serverSearch?: boolean
  children: React.ReactNode
}) {
  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        onOpenChange(next)
        if (!next) onSearch("")
      }}
    >
      {field ? (
        <FieldPickerTrigger>{trigger}</FieldPickerTrigger>
      ) : (
        <CrumbPickerTrigger name="machine:{machine}">{trigger}</CrumbPickerTrigger>
      )}
      <PopoverContent
        align="start"
        className={cn("max-w-(--available-width) gap-0 p-0", field ? "w-(--anchor-width)" : `w-80 ${headerPanel}`)}
      >
        <Command shouldFilter={!serverSearch} defaultValue={current}>
          <CommandInput placeholder={placeholder} value={search} onValueChange={onSearch} />
          <CommandList>
            <CommandEmpty>{empty}</CommandEmpty>
            {children}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}
