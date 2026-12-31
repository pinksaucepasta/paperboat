"use client"

import { Autocomplete } from "@base-ui/react/autocomplete"
import { MagnifyingGlassIcon, XIcon } from "@phosphor-icons/react"
import { useMemo, useState } from "react"
import { completions, type Completion } from "@/lib/inspector/search"
import type { Capture } from "@/lib/inspector/feed"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/input-group"
import { TextButton } from "@/components/text-button"

/** The search field of the requests: words, and filters written as text (`status:5xx`) that it completes. */
export function InspectorSearch({
  value,
  onChange,
  records,
}: {
  value: string
  onChange: (value: string) => void
  records: Capture[]
}) {
  const [open, setOpen] = useState(false)
  const items = useMemo(() => (open ? completions(value, records) : []), [open, value, records])
  return (
    <Autocomplete.Root
      items={items}
      mode="none"
      value={value}
      // Escape closes the list; with none open it would empty the field.
      onValueChange={(next, { reason }) => reason !== "escape-key" && onChange(next)}
      open={open && items.length > 0}
      onOpenChange={setOpen}
      openOnInputClick
      itemToStringValue={(item: Completion) => item.value}
    >
      <Autocomplete.InputGroup render={<InputGroup className="h-8 border-transparent bg-surface dark:bg-surface" />}>
        <InputGroupAddon>
          <MagnifyingGlassIcon className="size-4" />
        </InputGroupAddon>
        <Autocomplete.Input
          render={<InputGroupInput className="md:text-sm" />}
          aria-label="Search requests"
          placeholder="Search path, headers, body"
          spellCheck={false}
          autoCapitalize="none"
        />
        {value && (
          <InputGroupAddon align="inline-end">
            <TextButton
              aria-label="Clear search"
              onClick={() => onChange("")}
              className="text-muted-foreground outline-none hover:text-foreground"
            >
              <XIcon className="size-3.5" />
            </TextButton>
          </InputGroupAddon>
        )}
      </Autocomplete.InputGroup>
      <Autocomplete.Portal>
        <Autocomplete.Positioner className="isolate z-50 outline-none" sideOffset={4} align="start">
          <Autocomplete.Popup className="max-h-(--available-height) w-(--anchor-width) min-w-56 overflow-y-auto rounded-lg bg-popover p-1 text-popover-foreground shadow-md ring-1 ring-foreground/10">
            <Autocomplete.List>
              {(item: Completion) => (
                <Autocomplete.Item
                  key={item.value}
                  value={item}
                  // A filter's name was taken: go on with its values.
                  onClick={() => item.value.endsWith(":") && setTimeout(() => setOpen(true))}
                  className="flex min-h-7 cursor-default items-center gap-3 rounded-md px-2 py-1 text-xs outline-hidden select-none data-highlighted:bg-accent"
                >
                  <span className="min-w-0 truncate font-mono">{item.label}</span>
                  {item.detail && (
                    <span className="ml-auto shrink-0 truncate text-muted-foreground">{item.detail}</span>
                  )}
                </Autocomplete.Item>
              )}
            </Autocomplete.List>
          </Autocomplete.Popup>
        </Autocomplete.Positioner>
      </Autocomplete.Portal>
    </Autocomplete.Root>
  )
}
