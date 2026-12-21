"use client"

import { CaretDownIcon, PauseIcon, PlayIcon, TrashIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useDeferredValue, useEffect, useState } from "react"
import { useApiQuery, useMachine } from "@/lib/api"
import { useInspectorChannel, type ChannelPhase } from "@/lib/inspector/channel"
import { useCaptureFeed, type Capture } from "@/lib/inspector/feed"
import { hostOf, isRouting, previewPoll, previewQuery, type Preview } from "@/lib/tunnels"
import { CaptureDetail, CaptureRow, pathOf } from "@/components/tunnels/inspector-detail"
import { ConfirmAction, SearchField, ViewToggle } from "@/components/list-toolbar"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { ended } from "@/components/tunnels/preview-list"
import { useNow } from "@/lib/use-now"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

type StatusClass = "all" | "2xx" | "3xx" | "4xx" | "5xx"
const METHODS = ["All", "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"]

/** Previews → Inspect: a preview's captured requests, live (PLAN F17). */
export function InspectorPage({ id }: { id: string }) {
  const query = useApiQuery({ ...previewQuery(id), refetchInterval: previewPoll(10_000) })
  const preview = query.data
  const now = useNow(10_000)
  return (
    <>
      <PageHeader>
        <CrumbLink href="/previews">Previews</CrumbLink>
        {preview ? (
          <Crumb>{hostOf(preview.endpoint) || "Ended preview"}</Crumb>
        ) : (
          <Skeleton className="my-0.5 h-4 w-24" />
        )}
        <Crumb>Inspect</Crumb>
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-4 px-4 py-6 md:px-8 md:py-8">
        {query.isError ? (
          <State title="Preview not found" detail={<ErrorMessage error={query.error} />} />
        ) : !preview ? (
          // What comes next is the connecting state, so the page loads as it.
          <State title="Connecting" detail="Opening an encrypted connection to the machine…" />
        ) : ended(preview, now) ? (
          <State title="Preview stopped" detail="This preview has stopped. Start a new preview to inspect requests." />
        ) : (
          <Inspector preview={preview} onDenied={query.refetch} />
        )}
      </main>
    </>
  )
}

function State({ title, detail, children }: { title: string; detail: React.ReactNode; children?: React.ReactNode }) {
  return (
    <Empty className="py-16" data-inspector-state={title}>
      <EmptyHeader>
        <EmptyTitle>{title}</EmptyTitle>
        <EmptyDescription>{detail}</EmptyDescription>
      </EmptyHeader>
      {children}
      <Button variant="outline" size="sm" render={<Link href="/previews" />} nativeButton={false}>
        All previews
      </Button>
    </Empty>
  )
}

const phaseText = (machine: string): Record<Exclude<ChannelPhase, "ready">, [string, string]> => ({
  connecting: ["Connecting", `Opening an encrypted connection to ${machine}…`],
  reconnecting: ["Connection lost", `Reconnecting to ${machine}…`],
  offline: ["Machine offline", `${machine} isn’t connected. Retrying…`],
  denied: ["Not allowed", "You need inspect access. Ask the preview’s owner."],
  update: ["Machine needs an update", `Update Paperboat on ${machine} to inspect its previews.`],
  gone: ["Preview not found", "This preview no longer exists."],
})

function Inspector({ preview, onDenied }: { preview: Preview; onDenied: () => unknown }) {
  // The server grants inspection only while the preview routes. While it starts or its machine
  // reconnects, a refusal means 'wait', not 'not allowed'; the list collected so far stays.
  const routing = isRouting(preview)
  const machine = useMachine(preview.owner_machine_id).data?.alias || "the machine"
  const phases = phaseText(machine)
  const waiting = `Reconnecting to ${machine}… Requests appear again when it’s back.`
  const channel = useInspectorChannel(preview.id, preview.owner_machine_id, true, routing)
  // A refusal right after the owner stops the preview is the stop, not a lost right: re-read the preview now.
  useEffect(() => {
    if (channel.phase === "denied") void onDenied()
  }, [channel.phase, onDenied])
  const [paused, setPaused] = useState(false)
  const feed = useCaptureFeed(channel, preview.id, paused)
  const [selected, setSelected] = useState("")
  const [method, setMethod] = useShellState("tunnels/inspector-page.tsx:method", "All")
  const [status, setStatus] = useShellState<StatusClass>("tunnels/inspector-page.tsx:status", "all")
  const [search, setSearch] = useShellState("tunnels/inspector-page.tsx:search", "")
  const text = useDeferredValue(search.trim().toLowerCase())
  const [clearing, setClearing] = useShellState("tunnels/inspector-page.tsx:clearing", false)

  // Final states replace the page; while reconnecting the last list stays visible under a notice.
  if (!routing && channel.phase !== "ready" && feed.records.length === 0)
    return <State title="Waiting for the preview" detail={waiting} />
  if (
    channel.phase !== "ready" &&
    (feed.records.length === 0 || ["denied", "update", "gone"].includes(channel.phase))
  ) {
    const [title, detail] = phases[channel.phase]
    return <State title={title} detail={channel.phase === "denied" && channel.message ? channel.message : detail} />
  }

  const shown = feed.records.filter(
    (record) =>
      (method === "All" || record.method === method) &&
      (status === "all" || String(record.response_status).startsWith(status[0])) &&
      (!text || pathOf(record.url).toLowerCase().includes(text)),
  )
  const current = feed.records.find((record) => record.id === selected)

  const policy = async (enabled: boolean, bodies: boolean) => {
    try {
      await feed.setPolicy(enabled, bodies)
    } catch (error) {
      errorToast("Couldn’t change capture", error)
    }
  }

  return (
    <section className="flex flex-col gap-3" data-inspector-phase={channel.phase} data-capture={feed.capture}>
      {channel.phase !== "ready" && (
        <p className="text-sm text-muted-foreground" role="status">
          {routing ? phases[channel.phase][1] : waiting}
        </p>
      )}
      <div className="flex flex-wrap items-center gap-2">
        <SearchField value={search} onChange={setSearch} placeholder="Filter by path" />
        <MethodFilter value={method} onChange={setMethod} />
        <ViewToggle
          value={status}
          onChange={setStatus}
          views={(["all", "2xx", "3xx", "4xx", "5xx"] as const).map((value) => ({
            value,
            label: value === "all" ? "All" : value,
          }))}
        />
        <Button variant="outline" size="sm" onClick={() => setPaused(!paused)}>
          {paused ? <PlayIcon /> : <PauseIcon />}
          {paused ? "Resume" : "Pause"}
        </Button>
        {channel.canReplay && (
          <div className="ml-auto flex items-center gap-4 text-sm">
            <label className="flex items-center gap-2">
              <Switch checked={feed.capture === "on"} onCheckedChange={(on) => void policy(on, feed.bodies)} />
              Capture
            </label>
            <label
              className="flex items-center gap-2"
              title="Keep request and response bodies on the machine; needed to replay"
            >
              <Switch
                checked={feed.bodies}
                disabled={feed.capture !== "on"}
                onCheckedChange={(on) => void policy(true, on)}
              />
              Bodies
            </label>
            <Button variant="outline" size="sm" onClick={() => setClearing(true)}>
              <TrashIcon />
              Clear
            </Button>
          </div>
        )}
      </div>
      {feed.capture === "off" && feed.records.length === 0 ? (
        <State
          title="Capture is off"
          detail={
            channel.canReplay
              ? "Turn on Capture to record requests to this preview."
              : "Ask the preview’s owner to turn on capture."
          }
        />
      ) : feed.records.length === 0 ? (
        <p className="py-16 text-center text-sm text-muted-foreground" data-inspector-state="No requests yet">
          No requests yet. Open{" "}
          <a
            href={preview.endpoint}
            target="_blank"
            rel="noopener"
            className="text-foreground underline underline-offset-4"
          >
            {hostOf(preview.endpoint)}
          </a>{" "}
          to see them here.
        </p>
      ) : (
        <Panes
          machine={machine}
          shown={shown}
          selected={current}
          onSelect={setSelected}
          load={feed.load}
          onReplay={channel.canReplay ? feed.replay : undefined}
        />
      )}
      <ConfirmAction
        open={clearing}
        onOpenChange={setClearing}
        title="Clear captured requests?"
        description="Every captured request for this preview is deleted from the machine."
        action="Clear"
        pending="Clearing…"
        mutation={{ mutationFn: feed.clear, onSuccess: () => setSelected("") }}
      />
    </section>
  )
}

function MethodFilter({ value, onChange }: { value: string; onChange: (value: string) => void }) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="outline" size="sm" />}>
        {value === "All" ? "Method" : value}
        <CaretDownIcon />
      </DropdownMenuTrigger>
      <DropdownMenuContent>
        <DropdownMenuRadioGroup value={value} onValueChange={(next) => onChange(String(next))}>
          {METHODS.map((entry) => (
            <DropdownMenuRadioItem key={entry} value={entry}>
              {entry}
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function Panes({
  machine,
  shown,
  selected,
  onSelect,
  load,
  onReplay,
}: {
  machine: string
  shown: Capture[]
  selected?: Capture
  onSelect: (id: string) => void
  load: (id: string) => Promise<Capture>
  onReplay?: (id: string) => Promise<unknown>
}) {
  return (
    <div className="grid gap-6 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
      <div className="max-h-[70vh] overflow-auto">
        <table className="w-full table-fixed text-sm" data-inspector-list>
          <colgroup>
            <col className="w-20" />
            <col />
            <col className="w-16" />
            <col className="hidden w-20 sm:table-column" />
            <col className="hidden w-24 md:table-column" />
          </colgroup>
          <thead className="sticky top-0 border-b border-divider bg-background text-left text-xs text-muted-foreground">
            <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
              <th>Method</th>
              <th>Path</th>
              <th>Status</th>
              <th className="hidden text-right sm:table-cell">Duration</th>
              <th className="hidden text-right md:table-cell">Time</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-divider border-b border-divider">
            {shown.map((record) => (
              <CaptureRow
                key={record.id}
                record={record}
                replay={Boolean(record.replay_of)}
                selected={record.id === selected?.id}
                onSelect={() => onSelect(record.id)}
              />
            ))}
          </tbody>
        </table>
        {shown.length === 0 && <p className="py-12 text-center text-sm text-muted-foreground">No requests match</p>}
      </div>
      <div className="min-w-0">
        {selected ? (
          <CaptureDetail key={selected.id} record={selected} machine={machine} load={load} onReplay={onReplay} />
        ) : (
          <p className="py-12 text-center text-sm text-muted-foreground">Select a request to see its details</p>
        )}
      </div>
    </div>
  )
}
