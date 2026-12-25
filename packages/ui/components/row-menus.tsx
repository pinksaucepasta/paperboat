"use client"

import { DotsThreeVerticalIcon, type Icon } from "@phosphor-icons/react"
import Link from "next/link"
import { Button } from "@/components/button"
import {
  ContextMenu,
  ContextMenuCheckboxItem,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "@/components/context-menu"
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { useShellState } from "@/lib/use-shell-state"

/** One menu, shown two ways for every table row: the row's "…" button and a right-click anywhere on it. */
export type Entry =
  | {
      kind: "item"
      label: string
      icon?: Icon
      href?: string
      onSelect?: () => void
      destructive?: boolean
      disabled?: boolean
    }
  | {
      kind: "check"
      label: string
      icon: Icon
      checked: boolean
      disabled: boolean
      onChange: (checked: boolean) => void
    }
  | { kind: "separator" }

const dropdownParts = {
  Item: DropdownMenuItem,
  CheckboxItem: DropdownMenuCheckboxItem,
  Separator: DropdownMenuSeparator,
}
const contextParts = {
  Item: ContextMenuItem,
  CheckboxItem: ContextMenuCheckboxItem,
  Separator: ContextMenuSeparator,
}

function MenuEntries({ entries, parts }: { entries: Entry[]; parts: typeof dropdownParts | typeof contextParts }) {
  const { Item, CheckboxItem, Separator } = parts
  return entries.map((entry, index) => {
    if (entry.kind === "separator") return <Separator key={index} />
    const { icon: EntryIcon, label } = entry
    if (entry.kind === "check") {
      return (
        <CheckboxItem key={label} checked={entry.checked} disabled={entry.disabled} onCheckedChange={entry.onChange}>
          <entry.icon /> {label}
        </CheckboxItem>
      )
    }
    return (
      <Item
        key={label}
        variant={entry.destructive ? "destructive" : "default"}
        disabled={entry.disabled}
        onClick={entry.onSelect}
        render={entry.href ? <Link href={entry.href} /> : undefined}
      >
        {EntryIcon && <EntryIcon />} {label}
      </Item>
    )
  })
}

function RowAction({
  label,
  icon: ActionIcon,
  disabled,
  onSelect,
}: {
  label: string
  icon: Icon
  disabled?: boolean
  onSelect: () => void
}) {
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <Button
            variant="ghost"
            size="icon-lg"
            aria-label={label}
            disabled={disabled}
            onClick={onSelect}
            className="relative z-10 text-muted-foreground hover:text-foreground"
          />
        }
      >
        <ActionIcon className="size-4" />
      </TooltipTrigger>
      <TooltipContent>{label}</TooltipContent>
    </Tooltip>
  )
}

/** The row's "…" button and its menu. */
export function RowMenuButton({ label, entries }: { label: string; entries: Entry[] }) {
  // A menu opened while the page is still arriving stays open when the page replaces its shell.
  const [open, setOpen] = useShellState(`row-menus.tsx:${label}`, false)
  return (
    <DropdownMenu open={open} onOpenChange={setOpen}>
      <DropdownMenuTrigger
        render={
          <Button
            variant="ghost"
            size="icon-lg"
            aria-label={label}
            className="relative z-10 text-muted-foreground hover:text-foreground"
          />
        }
      >
        <DotsThreeVerticalIcon weight="bold" className="size-4" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-56">
        <MenuEntries entries={entries} parts={dropdownParts} />
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/**
 * Wraps a table row: right-clicking anywhere on it opens its menu, and the row receives the "…"
 * button that opens the same menu. Machines and terminals use it, so their rows behave alike.
 */
export function RowMenus({
  label,
  action,
  entries,
  dialogs,
  row,
}: {
  label: string
  /** What the row's object is mostly for, as a button beside the "…" (a phone's Send files). */
  action?: { label: string; icon: Icon; disabled?: boolean; onSelect: () => void }
  entries: Entry[]
  dialogs?: React.ReactNode
  row: (actions: React.ReactNode) => React.ReactElement
}) {
  const button = <RowMenuButton label={label} entries={entries} />
  return (
    <>
      <ContextMenu>
        <ContextMenuTrigger
          // Right edges line up in every row: a second button grows to the left, never pushes the "…" out.
          render={row(
            <span className="flex items-center justify-end">
              {action && <RowAction {...action} />}
              {button}
            </span>,
          )}
        />
        <ContextMenuContent className="w-56">
          <MenuEntries entries={entries} parts={contextParts} />
        </ContextMenuContent>
      </ContextMenu>
      {dialogs}
    </>
  )
}
