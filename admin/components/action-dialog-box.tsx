"use client"

import { useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import type { ActionDialogProps } from "@/components/action-dialog"
import { ErrorMessage } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { OneTimeSecret, type Secret } from "@/components/one-time-secret"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { ApiError, useApiQuery, type Data } from "@/lib/api"
import { idempotencyKey } from "@/lib/request"

/** What ActionDialog opens, loaded with the first opening. */
export function ActionDialogBox<R>({
  open,
  onOpenChange: setOpen,
  wide,
  ...props
}: Omit<ActionDialogProps<R>, "trigger" | "open" | "onOpenChange"> & {
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const [busy, setBusy] = useState(false)
  // Something shown once is up: only its Done closes.
  const [held, setHeld] = useState(false)
  return (
    <Dialog open={open} onOpenChange={(next) => !busy && !held && setOpen(next)}>
      <DialogContent
        className={
          wide ? "max-h-[90svh] gap-4 overflow-y-auto sm:max-w-lg" : "max-h-[90svh] gap-4 overflow-y-auto sm:max-w-md"
        }
        showCloseButton={!busy && !held}
      >
        {/* Mounted only while open, so each opening starts empty. */}
        {open && (
          <Body
            {...props}
            busy={busy}
            setBusy={setBusy}
            hold={() => setHeld(true)}
            close={() => {
              setHeld(false)
              setOpen(false)
            }}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

type BodyProps<R> = Omit<ActionDialogProps<R>, "trigger" | "open" | "onOpenChange" | "wide"> & {
  busy: boolean
  setBusy: (busy: boolean) => void
  hold: () => void
  close: () => void
}

function Body<R>({ busy, setBusy, hold, close, ...props }: BodyProps<R>) {
  const client = useQueryClient()
  const [reason, setReason] = useState("")
  const [note, setNote] = useState("")
  const [typed, setTyped] = useState("")
  const [key, setKey] = useState(() => idempotencyKey())
  const [error, setError] = useState<Error>()
  const [once, setOnce] = useState<{ result: R; secrets: Secret[] }>()
  const why = reason.trim()
  const mailMode = useApiQuery<Data<"/v1/admin/status">>(["server-status"], props.mail ? "/v1/admin/status" : null).data
    ?.configuration?.mail_mode
  const mailOff = mailMode === "off"
  const ready =
    (!props.reason || why !== "") &&
    (!props.confirmName || typed.trim() === props.confirmName) &&
    props.valid !== false &&
    !busy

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
      if (secrets.length > 0) {
        hold()
        return setOnce({ result, secrets })
      }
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
      <>
        <DialogHeader>
          <DialogTitle>Save this now</DialogTitle>
        </DialogHeader>
        <OneTimeSecret
          secrets={once.secrets}
          onDone={() => {
            close()
            props.onDone?.(once.result)
          }}
        />
      </>
    )
  const mail = props.mail?.(why || "…")
  return (
    <>
      <DialogHeader>
        {/* Never cut, as in alert-dialog.tsx: it can ask for a yes, with a long name in it. */}
        <DialogTitle className="overflow-visible wrap-anywhere whitespace-normal" data-sentence>
          {props.title}
        </DialogTitle>
      </DialogHeader>
      <form
        onSubmit={submit}
        // Changed input after a failure is another action: the server refuses one key for two inputs.
        onChange={() => error && setKey(idempotencyKey())}
        aria-busy={busy}
        className="flex flex-col gap-4"
        data-action-dialog
      >
        {/* What the action does: the one sentence a confirm carries. */}
        {props.description && <p className="text-sm text-muted-foreground">{props.description}</p>}
        {typeof props.children === "function" ? props.children(error) : props.children}
        {props.reason && (
          <TextField
            label={
              props.reason === "sent"
                ? mailOff || mailMode === "unknown"
                  ? "Reason (shown to them)"
                  : "Reason (sent to them)"
                : "Reason"
            }
            value={reason}
            onChange={setReason}
            maxLength={500}
            hint={props.reason === "sent" ? undefined : "Kept in the audit log."}
          />
        )}
        {props.reason === "sent" && (
          <TextField
            label="Internal note"
            optional
            value={note}
            onChange={setNote}
            maxLength={500}
            hint="Only operators see it, in the audit log."
          />
        )}
        {mail && mailOff && <p className="text-sm">This server sends no mail, so tell them yourself.</p>}
        {mail && mailMode === "unknown" && (
          <p className="text-sm">The server cannot tell right now whether it sends mail. Try again in a moment.</p>
        )}
        {mail && !mailOff && mailMode !== "unknown" && (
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
            {error instanceof ApiError && error.status === 409 && (
              <span className="text-xs text-muted-foreground">
                Reload the page and look at the current state first.
              </span>
            )}
          </div>
        )}
        <DialogFooter>
          <Button type="button" size="lg" variant="outline" disabled={busy} onClick={close}>
            Cancel
          </Button>
          <Button type="submit" size="lg" variant={props.destructive ? "destructive" : "default"} disabled={!ready}>
            {busy ? props.pendingLabel : props.submitLabel}
          </Button>
        </DialogFooter>
      </form>
    </>
  )
}
