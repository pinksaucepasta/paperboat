"use client"

import dynamic from "next/dynamic"
import { useState } from "react"
import type { ActionDialogBox } from "@/components/action-dialog-box"
import type { Secret } from "@/components/one-time-secret"
import type { ActionHeaders } from "@/lib/api"
import { orReload } from "@/lib/load-later"

/** The shell fetches it once the page is idle: most dialogs are mounted only when they open. */
export const loadActionDialog = () => import("@/components/action-dialog-box").then((m) => m.ActionDialogBox)
const Box = dynamic(orReload(loadActionDialog)) as typeof ActionDialogBox

export type ActionDialogProps<R> = {
  /** The button that opens it; leave it out and pass `open` to open it from a menu. */
  trigger?: (open: () => void) => React.ReactNode
  open?: boolean
  onOpenChange?: (open: boolean) => void
  title: string
  /** What happens, to whom, and how to undo it. */
  description?: React.ReactNode
  /** The id of what it acts on. */
  target: string
  /** Ask why. "sent": the customer is told, so the reason is written for them, beside an own note. */
  reason?: boolean | "sent"
  /** The mail they get, shown below a "sent" reason. */
  mail?: (reason: string) => { subject: string; paragraphs: string[] }
  /** The name to type first, for what cannot be undone or hits a customer. */
  confirmName?: string
  destructive?: boolean
  submitLabel: string
  /** The submit label while it runs, such as "Saving…". */
  pendingLabel: string
  /** The fields; the caller keeps their state. A function gets the last failure, for a code field. */
  children?: React.ReactNode | ((error?: Error) => React.ReactNode)
  /** False keeps the submit button off. */
  valid?: boolean
  wide?: boolean
  /** The caller shows its next step instead of closing. */
  keepOpen?: boolean
  run: (headers: ActionHeaders) => Promise<R>
  secrets?: (result: R) => Secret[]
  onDone?: (result: R) => void
}

/**
 * Every operator write goes through here: what it does, its fields, why, the name typed when it cannot be taken back, one
 * retry key per attempt, the failure in place, and what is shown only once.
 */
export function ActionDialog<R>({ trigger, open: controlled, onOpenChange, ...props }: ActionDialogProps<R>) {
  const [own, setOwn] = useState(false)
  const open = controlled ?? own
  const setOpen = onOpenChange ?? setOwn
  // Stays from the first opening on, so closing keeps its animation.
  const [used, setUsed] = useState(open)
  if (open && !used) setUsed(true)
  return (
    <>
      {trigger?.(() => setOpen(true))}
      {used && <Box {...props} open={open} onOpenChange={setOpen} />}
    </>
  )
}
