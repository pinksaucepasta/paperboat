"use client"

import { CopyIcon, type Icon } from "@phosphor-icons/react"
import { Fragment, useState } from "react"
import { RowMenuButton, type Entry } from "@/components/row-menus"
import { copyWithToast } from "@/lib/clipboard"

export type DialogControl = { open: boolean; onOpenChange: (open: boolean) => void }

/** One entry of a "…" menu: it opens a confirmation (`dialog`), does something at once, or is a link. */
export type RowAction = {
  key: string
  label: string
  icon?: Icon
  destructive?: boolean
  dialog?: (control: DialogControl) => React.ReactNode
  onSelect?: () => void
  href?: string
}

export const copyAction = (what: string, value: string): RowAction => ({
  key: `copy-${what}`,
  label: `Copy ${what}`,
  icon: CopyIcon,
  onSelect: () => void copyWithToast(value, what),
})

/**
 * What a menu offers, and the confirmation it opened, which lives outside the menu so it stays when the menu closes.
 * What takes something away comes last, after a line.
 */
export function useRowActions(actions: RowAction[]): { entries: Entry[]; dialogs: React.ReactNode } {
  const [shown, setShown] = useState<string>()
  const entry = ({ key, label, icon, destructive, dialog, onSelect, href }: RowAction): Entry => ({
    kind: "item",
    label,
    icon,
    destructive,
    href,
    onSelect: dialog ? () => setShown(key) : onSelect,
  })
  const plain = actions.filter((a) => !a.destructive).map(entry)
  const risky = actions.filter((a) => a.destructive).map(entry)
  const open = actions.find((a) => a.key === shown)
  return {
    entries: [...plain, ...(plain.length > 0 && risky.length > 0 ? [{ kind: "separator" } as const] : []), ...risky],
    // Only the open confirmation is mounted, so each opening starts from current data (DESIGN.md: Dialogs).
    dialogs: open?.dialog && (
      <Fragment key={open.key}>
        {open.dialog({ open: true, onOpenChange: (next) => !next && setShown(undefined) })}
      </Fragment>
    ),
  }
}

/** The "…" button of a page's header. */
export function ActionMenu({ label, actions }: { label: string; actions: RowAction[] }) {
  const { entries, dialogs } = useRowActions(actions)
  if (actions.length === 0) return null
  return (
    <>
      <RowMenuButton label={label} entries={entries} />
      {dialogs}
    </>
  )
}
