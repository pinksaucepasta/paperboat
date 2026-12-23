"use client"

import { Fragment, useState } from "react"
import { RowMenuButton, type Entry } from "@/components/row-menus"

export type DialogControl = { open: boolean; onOpenChange: (open: boolean) => void }
export type RowAction = { key: string; label: string; destructive?: boolean; dialog: (control: DialogControl) => React.ReactNode }

/**
 * A row's "…" menu: each item opens its confirmation, which lives outside the menu so it stays open after the menu
 * closes. `data-actions` lists the offered keys, for checks. Destructive items come last.
 */
export function RowMenu({ label, actions, ...rest }: { label: string; actions: RowAction[] } & Record<`data-${string}`, string>) {
  const [shown, setShown] = useState<string>()
  if (actions.length === 0) return null
  const entry = ({ key, label, destructive }: RowAction): Entry => ({ kind: "item", label: `${label}…`, destructive, onSelect: () => setShown(key) })
  const plain = actions.filter((a) => !a.destructive).map(entry)
  const risky = actions.filter((a) => a.destructive).map(entry)
  return (
    <div className="flex justify-end" data-actions={actions.map((a) => a.key).join(" ")} {...rest}>
      <RowMenuButton
        label={`Actions for ${label}`}
        entries={[...plain, ...(plain.length > 0 && risky.length > 0 ? [{ kind: "separator" } as const] : []), ...risky]}
      />
      {/* Only the open confirmation is mounted, so each opening starts from current data (DESIGN.md: Dialogs). */}
      {actions
        .filter((a) => a.key === shown)
        .map((a) => (
          <Fragment key={a.key}>{a.dialog({ open: true, onOpenChange: (open) => setShown(open ? a.key : undefined) })}</Fragment>
        ))}
    </div>
  )
}
