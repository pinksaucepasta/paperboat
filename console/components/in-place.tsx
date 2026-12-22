"use client"

import { CheckIcon, CircleNotchIcon, PencilSimpleIcon, XIcon } from "@phosphor-icons/react"
import { Button } from "@/components/ui/button"

/** A field that reads as the text it edits: a faint dashed underline and no box. */
export const inPlaceInput =
  "h-auto w-auto max-w-full min-w-0 rounded-none border-0 border-b border-dashed border-border bg-transparent px-0 py-0 shadow-none focus-visible:border-ring focus-visible:ring-0 aria-invalid:ring-0 dark:bg-transparent"

/** The pencil after a value, on hover, focus and touch. `returned`: the edit just closed, so focus comes back here. */
export function EditPencil({ label, returned, onClick }: { label: string; returned: boolean; onClick: () => void }) {
  return (
    <Button
      variant="ghost"
      size="icon-sm"
      aria-label={label}
      autoFocus={returned}
      onClick={onClick}
      className="text-muted-foreground opacity-0 transition-opacity group-hover/title:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"
    >
      <PencilSimpleIcon className="size-4" />
    </Button>
  )
}

/** ✓ and ✕ after the field. */
export function InPlaceButtons({
  pending,
  invalid,
  onCancel,
}: {
  pending: boolean
  invalid: boolean
  onCancel: () => void
}) {
  return (
    <>
      <Button type="submit" variant="ghost" size="icon-sm" aria-label="Save" disabled={invalid || pending}>
        {pending ? <CircleNotchIcon className="size-4 animate-spin" /> : <CheckIcon className="size-4" />}
      </Button>
      <Button type="button" variant="ghost" size="icon-sm" aria-label="Cancel" onClick={onCancel} disabled={pending}>
        <XIcon className="size-4" />
      </Button>
    </>
  )
}
