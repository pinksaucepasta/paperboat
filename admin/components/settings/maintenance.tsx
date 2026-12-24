"use client"

import Link from "next/link"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { ErrorBlock } from "@/components/error-block"
import { futureTime, TextField } from "@/components/fields"
import { Facts, Panel } from "@/components/page"
import { dangerChip } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { operatorAction, useApiQuery, useCan, type Schemas } from "@/lib/api"
import { useNow } from "@/lib/use-now"

type Status = Schemas["MaintenanceStatus"]

/** Only admins may read the switch, so nobody else asks for it. */
function useMaintenance() {
  return useApiQuery<Status>(["maintenance"], useCan("admin") ? "/v1/admin/maintenance" : null, 10_000)
}

const servers = (s: Status) => `${s.servers_on} of ${s.servers} ${s.servers === 1 ? "server" : "servers"}`

function ByFile({ machines }: { machines: string[] }) {
  if (machines.length === 0) return null
  return (
    <span className="wrap-anywhere">
      On by a file on {machines.join(", ")}. To end it there, run <code className="font-mono whitespace-nowrap">paperboat-server maintenance off</code> on that machine.
    </span>
  )
}

/** On every page while any server is in maintenance. A read that fails shows nothing and breaks nothing. */
export function MaintenanceBar() {
  const s = useMaintenance().data
  if (!s || (!s.on && s.servers_on_by_file.length === 0)) return null
  return (
    <aside className="flex flex-wrap items-baseline gap-x-4 gap-y-1 bg-warning/15 px-4 py-2 text-sm" aria-label="Maintenance" data-maintenance-bar>
      <span className="font-medium">{s.on ? "Maintenance is on" : "Some servers are in maintenance"}</span>
      <span className="text-muted-foreground">
        {s.since && (
          <>
            Since <Time iso={s.since} />
            {s.by && ` by ${s.by}`}.{" "}
          </>
        )}
        {servers(s)}.
      </span>
      <Link href="/settings?tab=emergency" className="font-medium underline underline-offset-4">
        Manage
      </Link>
      <span className="basis-full text-muted-foreground empty:hidden">
        <ByFile machines={s.servers_on_by_file} />
      </span>
    </aside>
  )
}

export function Maintenance() {
  const status = useMaintenance()
  const s = status.data
  if (status.isPending) return <Skeleton className="h-24 w-full" />
  if (!s) return <ErrorBlock what="maintenance mode" error={status.error!} retry={() => status.refetch()} />
  return (
    <Panel
      title="Maintenance"
      action={
        s.on ? (
          <span className="flex gap-2">
            <Change status={s} />
            <SwitchOff />
          </span>
        ) : (
          <SwitchOn />
        )
      }
    >
      {s.on ? (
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
        <p className="max-w-prose text-sm text-muted-foreground">For emergencies. Nothing works for users until you switch it off, and everything says why. Direct connections between computers that are already open stay open.</p>
      )}
      {s.servers_on_by_file.length > 0 && (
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

const put = (h: Parameters<typeof operatorAction>[2], body: Schemas["MaintenanceInput"]) => operatorAction("PUT", "/v1/admin/maintenance", h, body)

/** The text and the expected end, asked when it is switched on and when they are changed. */
function NoticeDialog({ status, confirmName, trigger, ...dialog }: { status?: Status; confirmName?: string; title: string; description: string; submitLabel: string; trigger: (open: () => void) => React.ReactNode }) {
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
        <TextField label="Expected back" optional type="datetime-local" value={end} onChange={setEnd} wrong={expected === undefined} hint={expected === undefined ? "Pick a time in the future." : "Only shown. It never ends by itself."} />
      </ActionDialog>
    </>
  )
}

function SwitchOn() {
  return (
    <NoticeDialog
      title="Turn on maintenance?"
      description="Every request of users, computers and tunnels is refused until you switch it off."
      submitLabel="Turn on"
      // The server has no name of its own; the address of its panel is what tells one server from another.
      confirmName={typeof window === "undefined" ? undefined : window.location.hostname}
      trigger={(open) => (
        <Button variant="secondary" size="lg" className={dangerChip} onClick={open}>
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
      submitLabel="Switch off"
      run={(h) => put(h, { on: false })}
      trigger={(open) => (
        <Button size="lg" onClick={open}>
          Switch off
        </Button>
      )}
    />
  )
}
