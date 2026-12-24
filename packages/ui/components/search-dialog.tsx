"use client"

import { CircleNotchIcon } from "@phosphor-icons/react"
import type { Icon } from "@phosphor-icons/react/lib"
import { SearchButton } from "@/components/search-button"
import { CommandDialog, CommandEmpty, CommandItem, CommandList } from "@/components/command"

type Box = {
  open: boolean
  onOpenChange: (open: boolean) => void
  description: string
  children: React.ReactNode
}

/** The header's search button and the box it (or ⌘K / Ctrl+K) opens. */
export function SearchDialog(props: Box) {
  const { open, onOpenChange } = props
  return (
    <>
      <SearchButton onOpen={() => onOpenChange(true)} onShortcut={() => onOpenChange(!open)} />
      <SearchBox {...props} />
    </>
  )
}

/** The box alone. Its content is mounted per opening. */
export function SearchBox({ open, onOpenChange, description, children }: Box) {
  return (
    <CommandDialog
      open={open}
      onOpenChange={onOpenChange}
      title="Search"
      description={description}
      className="top-2 sm:top-[12vh] sm:max-w-xl"
    >
      {open && children}
    </CommandDialog>
  )
}

/** The results, with what stands there while there are none. */
export function SearchList({
  searching,
  empty = "Nothing found",
  children,
}: {
  searching: boolean
  empty?: string
  children: React.ReactNode
}) {
  return (
    <CommandList className="max-h-[60dvh] sm:max-h-96" data-searching={searching || undefined}>
      <CommandEmpty>
        {searching ? (
          <span className="inline-flex items-center gap-2">
            <CircleNotchIcon className="size-3.5 animate-spin" /> Searching…
          </span>
        ) : (
          empty
        )}
      </CommandEmpty>
      {children}
    </CommandList>
  )
}

/** Finger-sized on a phone, compact beside a keyboard; cmdk's own check marks nothing here. */
export const searchRow = "max-sm:min-h-11 [&_[data-slot=command-check]]:hidden"

export function SearchRow({
  icon: Icon,
  children,
  ...item
}: {
  value: string
  icon?: Icon
  onSelect: () => void
  children: React.ReactNode
}) {
  return (
    <CommandItem {...item} className={searchRow}>
      {Icon && <Icon className="text-muted-foreground" />}
      {children}
    </CommandItem>
  )
}

/** What tells a row from its namesakes, on the right; it gives way to the name first. */
export function SearchAside({ children }: { children?: React.ReactNode }) {
  if (!children) return null
  return (
    <span className="ml-auto max-w-1/2 shrink-0 truncate text-xs font-normal text-muted-foreground">{children}</span>
  )
}
