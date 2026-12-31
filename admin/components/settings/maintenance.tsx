"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { ErrorBlock } from "@/components/error-block"
import { ByFile, servers, useMaintenance } from "@/components/maintenance-bar"
import { futureTime, TextField } from "@/components/fields"
import { Facts, Panel } from "@/components/page"
import { dangerChip } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { operatorAction, type Schemas } from "@/lib/api"
import { useNow } from "@/lib/use-now"

type Status = Schemas["MaintenanceStatus"]

export function Maintenance() {
  const status = useMaintenance()
  const s = status.data
  // Off is the rule, so that is what stands while it loads.
  if (!s && !status.isPending)
    return <ErrorBlock what="maintenance mode" error={status.error} retry={() => status.refetch()} />
  return (
    <Panel
      title="Maintenance"
      action={
        s?.on ? (
          <span className="flex gap-2">
            <Change status={s} />
            <SwitchOff />
          </span>
        ) : (
          <SwitchOn disabled={!s} />
        )
      }
    >
      {s?.on ? (
        <Facts
          rows={[
            s.since !== undefined && ["Since", <Time key="since" iso={s.since} />],
            s.by !== undefined && ["Switched on by", s.by],
            ["Servers", servers(s)],
            ["Expected back", s.expected_end ? <Time key="end" iso={s.expected_end} /> : "Not said"],
            ["What people read", s.text || "Only that Paperboat is under maintenance"],
          ]}
        />
      ) : (
        <p className="max-w-prose text-sm text-muted-foreground">
          For emergencies. Nothing works for users until you switch it off, and everything says why. Direct connections
          between computers that are already open stay open.
        </p>
      )}
      {s && s.servers_on_by_file.length > 0 && (
        <p className="max-w-prose text-sm text-muted-foreground">
          <ByFile machines={s.servers_on_by_file} />
        </p>
      )}
    </Panel>
  )
}

/** A time of the server as an `<input type="datetime-local">` takes it: in the viewer's zone, empty once it has passed. */
function localInput(iso: string | null | undefined, now: number): string {
  const at = new Date(iso ?? NaN)
  if (!(at.getTime() > now)) return ""
  return new Date(at.getTime() - at.getTimezoneOffset() * 60_000).toISOString().slice(0, 16)
}

const put = (h: Parameters<typeof operatorAction>[2], body: Schemas["MaintenanceInput"]) =>
  operatorAction("PUT", "/v1/admin/maintenance", h, body)

/** The text and the expected end, asked when it is switched on and when they are changed. */
function NoticeDialog({
  status,
  confirmName,
  trigger,
  ...dialog
}: {
  status?: Status
  confirmName?: string
  title: string
  description: string
  submitLabel: string
  pendingLabel: string
  trigger: (open: () => void) => React.ReactNode
}) {
  const [open, setOpen] = useState(false)
  const [text, setText] = useState("")
  const [end, setEnd] = useState("")
  const now = useNow()
  const expected = futureTime(end, now)
  return (
    <>
      {trigger(() => {
        setText(status?.text ?? "")
        setEnd(localInput(status?.expected_end, now))
        setOpen(true)
      })}
      <ActionDialog
        {...dialog}
        open={open}
        onOpenChange={setOpen}
        target="maintenance"
        destructive={confirmName !== undefined}
        confirmName={confirmName}
        reason
        valid={expected !== undefined}
        run={(h) => put(h, { on: true, text: text.trim(), expected_end: expected || null })}
      >
        <TextField label="What people read" optional value={text} onChange={setText} maxLength={500} />
        <TextField
          label="Expected back"
          optional
          type="datetime-local"
          value={end}
          onChange={setEnd}
          wrong={expected === undefined}
          hint={expected === undefined ? "Pick a time in the future." : "Only shown. It never ends by itself."}
        />
      </ActionDialog>
    </>
  )
}

function SwitchOn({ disabled }: { disabled: boolean }) {
  return (
    <NoticeDialog
      title="Turn on maintenance?"
      description="Every request of users, computers and tunnels is refused until you switch it off."
      submitLabel="Turn on"
      pendingLabel="Turning on…"
      // The server has no name of its own; the address of its panel is what tells one server from another.
      confirmName={typeof window === "undefined" ? undefined : window.location.hostname}
      trigger={(open) => (
        <Button variant="secondary" size="lg" className={dangerChip} disabled={disabled} onClick={open}>
          Turn on
        </Button>
      )}
    />
  )
}

function Change({ status }: { status: Status }) {
  return (
    <NoticeDialog
      status={status}
      title="Change the maintenance notice"
      description="Maintenance stays on. People see the new text and time."
      submitLabel="Save"
      pendingLabel="Saving…"
      trigger={(open) => (
        <Button variant="outline" size="lg" onClick={open}>
          Change
        </Button>
      )}
    />
  )
}

function SwitchOff() {
  return (
    <ActionDialog
      title="Switch maintenance off?"
      description="Users, computers and tunnels work again. Computers come back over a few minutes."
      target="maintenance"
      reason
      submitLabel="Turn off"
      pendingLabel="Turning off…"
      run={(h) => put(h, { on: false })}
      trigger={(open) => (
        <Button size="lg" onClick={open}>
          Turn off
        </Button>
      )}
    />
  )
}
