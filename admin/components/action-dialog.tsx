"use client"

import { useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { CommandBlock } from "@/components/command-block"
import { ErrorMessage } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { ApiError, useApiQuery, type ActionHeaders, type Data } from "@/lib/api"

/** A value the server shows once (an invitation, recovery codes): shown with a copy button until it is ticked as saved. */
export type OneTimeSecret = { label: string; value: string }

type Props<R> = {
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
  /** The fields; the caller keeps their state. */
  children?: React.ReactNode
  /** False keeps the submit button off. */
  valid?: boolean
  wide?: boolean
  /** The caller shows its next step instead of closing. */
  keepOpen?: boolean
  run: (headers: ActionHeaders) => Promise<R>
  secrets?: (result: R) => OneTimeSecret[]
  onDone?: (result: R) => void
}

/**
 * Every operator write goes through here: what it does, its fields, why, the name typed when it cannot be taken back, one
 * retry key per attempt, the failure in place, and what is shown only once.
 */
export function ActionDialog<R>({ trigger, open: controlled, onOpenChange, wide, ...props }: Props<R>) {
  const [own, setOwn] = useState(false)
  const [busy, setBusy] = useState(false)
  const open = controlled ?? own
  const setOpen = onOpenChange ?? setOwn
  return (
    <>
      {trigger?.(() => setOpen(true))}
      <Dialog open={open} onOpenChange={(next) => !busy && setOpen(next)}>
        <DialogContent className={wide ? "max-h-[90svh] gap-4 overflow-y-auto sm:max-w-lg" : "max-h-[90svh] gap-4 overflow-y-auto sm:max-w-md"} showCloseButton={!busy}>
          {/* Mounted only while open, so each opening starts empty. */}
          {open && <Body {...props} busy={busy} setBusy={setBusy} close={() => setOpen(false)} />}
        </DialogContent>
      </Dialog>
    </>
  )
}

type BodyProps<R> = Omit<Props<R>, "trigger" | "open" | "onOpenChange" | "wide"> & { busy: boolean; setBusy: (busy: boolean) => void; close: () => void }

function Body<R>({ busy, setBusy, close, ...props }: BodyProps<R>) {
  const client = useQueryClient()
  const [reason, setReason] = useState("")
  const [note, setNote] = useState("")
  const [typed, setTyped] = useState("")
  const [key, setKey] = useState(() => crypto.randomUUID())
  const [error, setError] = useState<Error>()
  const [once, setOnce] = useState<{ result: R; secrets: OneTimeSecret[] }>()
  const why = reason.trim()
  const mailOff = useApiQuery<Data<"/v1/admin/status">>(["server-status"], props.mail ? "/v1/admin/status" : null).data?.configuration?.mail_mode === "off"
  const ready = (!props.reason || why !== "") && (!props.confirmName || typed.trim() === props.confirmName) && props.valid !== false && !busy

  async function submit(event: React.FormEvent) {
    event.preventDefault()
    if (!ready) return
    setBusy(true)
    setError(undefined)
    try {
      const result = await props.run({ target: props.target, reason: why, note: note.trim(), key })
      void client.invalidateQueries()
      if (props.keepOpen) return
      const secrets = props.secrets?.(result) ?? []
      if (secrets.length > 0) return setOnce({ result, secrets })
      close()
      props.onDone?.(result)
    } catch (e) {
      // The key is kept: trying an unknown outcome again must not apply the action twice.
      setError(e as Error)
    } finally {
      setBusy(false)
    }
  }

  if (once)
    return (
      <Once
        secrets={once.secrets}
        done={() => {
          close()
          props.onDone?.(once.result)
        }}
      />
    )
  const mail = props.mail?.(why || "…")
  return (
    <>
      <DialogHeader>
        <DialogTitle>{props.title}</DialogTitle>
        {props.description && <DialogDescription>{props.description}</DialogDescription>}
      </DialogHeader>
      <form
        onSubmit={submit}
        // Changed input after a failure is another action: the server refuses one key for two inputs.
        onChange={() => error && setKey(crypto.randomUUID())}
        aria-busy={busy}
        className="flex flex-col gap-4"
        data-action-dialog
      >
        {props.children}
        {props.reason && <TextField label={props.reason === "sent" ? (mailOff ? "Reason (shown to them)" : "Reason (sent to them)") : "Reason"} value={reason} onChange={setReason} maxLength={500} hint={props.reason === "sent" ? undefined : "Kept in the audit log."} />}
        {props.reason === "sent" && <TextField label="Internal note" optional value={note} onChange={setNote} maxLength={500} hint="Only operators see it, in the audit log." />}
        {mail && mailOff && <p className="text-sm">This server sends no mail, so tell them yourself.</p>}
        {mail && !mailOff && (
          <div className="flex flex-col gap-2 rounded-lg bg-surface p-3 text-xs" data-mail-preview>
            <span className="font-medium">{mail.subject}</span>
            {mail.paragraphs.map((text) => (
              <p key={text} className="text-muted-foreground">
                {text}
              </p>
            ))}
          </div>
        )}
        {props.confirmName && (
          <TextField
            label={
              <span className="font-normal text-muted-foreground">
                Type <span className="font-medium wrap-anywhere text-foreground">{props.confirmName}</span> to confirm
              </span>
            }
            value={typed}
            onChange={setTyped}
            autoComplete="off"
            spellCheck={false}
          />
        )}
        {error && (
          <div role="alert" className="flex flex-col gap-1 text-sm text-destructive" data-action-error>
            <ErrorMessage error={error} />
            {error instanceof ApiError && error.status === 409 && <span className="text-xs text-muted-foreground">Reload the page and look at the current state first.</span>}
          </div>
        )}
        <DialogFooter>
          <Button type="button" size="lg" variant="outline" disabled={busy} onClick={close}>
            Cancel
          </Button>
          <Button type="submit" size="lg" variant={props.destructive ? "destructive" : "default"} disabled={!ready}>
            {busy ? "Working…" : props.submitLabel}
          </Button>
        </DialogFooter>
      </form>
    </>
  )
}

function Once({ secrets, done }: { secrets: OneTimeSecret[]; done: () => void }) {
  const [saved, setSaved] = useState(false)
  return (
    <>
      <DialogHeader>
        <DialogTitle>Save this now</DialogTitle>
        <DialogDescription>It won’t be shown again.</DialogDescription>
      </DialogHeader>
      {secrets.map((secret) => (
        <div key={secret.label} className="flex flex-col gap-1.5 text-sm" data-one-time-secret>
          <span className="font-medium">{secret.label}</span>
          <CommandBlock command={secret.value} label={`Copy ${secret.label}`} wrap={secret.value.includes("\n") ? "words" : true} />
        </div>
      ))}
      <label className="flex items-center gap-2 text-sm">
        <Checkbox checked={saved} onCheckedChange={(v) => setSaved(v === true)} />I saved it
      </label>
      <DialogFooter>
        <Button size="lg" disabled={!saved} onClick={done}>
          Done
        </Button>
      </DialogFooter>
    </>
  )
}
