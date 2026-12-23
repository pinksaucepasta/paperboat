"use client"

import { PauseIcon, PlayIcon, TrashIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useDeferredValue, useState } from "react"
import { useApiQuery, useMachine } from "@/lib/api"
import { captureMatcher, type ReplayEdit } from "@/lib/inspector/capture"
import { pageFailure, useInspectorChannel, type ChannelPhase, type InspectorScope } from "@/lib/inspector/channel"
import { useCaptureFeed, type Capture, type OpenRequest } from "@/lib/inspector/feed"
import {
  hostOf,
  isRouting,
  previewPoll,
  previewQuery,
  routesQuery,
  tunnelQuery,
  urlOf,
  type Preview,
  type Tunnel,
  type TunnelRoute,
} from "@/lib/tunnels"
import { CaptureDetail, CaptureRow, durationMs, OpenRow, type Replay } from "@/components/tunnels/inspector-detail"
import { ConfirmAction, ListToolbar, UrlScope, useUrlFilter } from "@/components/list-toolbar"
import type { ListFilter } from "@/components/filters"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { Button } from "@/components/ui/button"
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { ended } from "@/components/tunnels/preview-list"
import { routeHost } from "@/components/tunnels/tunnel-hostnames"
import { useNow } from "@/lib/use-now"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

type Kind = InspectorScope["kind"]

const METHODS = ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"]
const STATUSES = { "2xx": "2xx", "3xx": "3xx", "4xx": "4xx", "5xx": "5xx", none: "No answer" }
const SIZES = { "10000": "Over 10 KB", "100000": "Over 100 KB", "1000000": "Over 1 MB", "10000000": "Over 10 MB" }
const DURATIONS = { "100": "Over 100 ms", "500": "Over 500 ms", "1000": "Over 1 s", "5000": "Over 5 s" }

/** Requests: what reached a preview or a tunnel, live (PLAN F17). */
export function InspectorPage({ kind, id }: { kind: Kind; id: string }) {
  return kind === "preview" ? (
    <PreviewInspector id={id} />
  ) : (
    <UrlScope>
      <TunnelInspector id={id} />
    </UrlScope>
  )
}

function Frame({ kind, id, name, children }: { kind: Kind; id: string; name?: string; children: React.ReactNode }) {
  return (
    <>
      <PageHeader>
        <CrumbLink href={`/${kind}s`}>{kind === "preview" ? "Previews" : "Tunnels"}</CrumbLink>
        {name ? (
          <CrumbLink href={`/${kind}s/${encodeURIComponent(id)}`}>{name}</CrumbLink>
        ) : (
          <Skeleton className="my-0.5 h-4 w-24" />
        )}
        <Crumb>Requests</Crumb>
      </PageHeader>
      <main className="mx-auto flex w-full max-w-7xl flex-1 flex-col gap-4 px-4 py-4 md:px-8 md:py-6">{children}</main>
    </>
  )
}

// What comes next is the connecting state, so the page loads as it.
const connecting = { title: "Connecting", detail: "Opening an encrypted connection to the machine…" }

function PreviewInspector({ id }: { id: string }) {
  const query = useApiQuery({ ...previewQuery(id), refetchInterval: previewPoll(10_000) })
  const preview = query.data
  const now = useNow(10_000)
  return (
    <Frame kind="preview" id={id} name={preview && (hostOf(preview.endpoint) || "Ended preview")}>
      {pageFailure(query) ? (
        <State
          kind="preview"
          title={pageFailure(query) === "gone" ? "Preview not found" : "Couldn’t load"}
          detail={<ErrorMessage error={query.error} />}
        />
      ) : !preview ? (
        <State kind="preview" {...connecting} />
      ) : ended(preview, now) ? (
        <State
          kind="preview"
          title="Preview stopped"
          detail="This preview has stopped. Start a new preview to inspect requests."
        />
      ) : (
        <Inspector
          scope={{ kind: "preview", resource: preview.id, route: preview.id }}
          machineId={preview.owner_machine_id}
          address={preview.endpoint}
          routing={isRouting(preview)}
          stillRouting={async () => {
            const { data } = (await query.refetch()) as { data?: Preview }
            return Boolean(data && isRouting(data))
          }}
        />
      )}
    </Frame>
  )
}

const routing = (tunnel?: Tunnel) => tunnel?.desired_state === "active"

const routeAddress = (route: TunnelRoute) => `${routeHost(route)}${route.path_prefix ?? ""}`

/** A tunnel's requests are kept per route: with several, the toolbar picks the address. */
function TunnelInspector({ id }: { id: string }) {
  const query = useApiQuery(tunnelQuery(id))
  const routes = useApiQuery(routesQuery(id))
  const [picked, setPicked] = useUrlFilter("route", "")
  const tunnel = query.data
  const web = routes.data?.filter((route) => route.protocol === "http" && route.desired_state === "active")
  const route = web?.find((each) => each.id === picked) ?? web?.[0]
  const failure = pageFailure(query)
  const failed = failure ? query.error : routes.isError && !routes.data ? routes.error : null
  return (
    <Frame kind="tunnel" id={id} name={tunnel?.name}>
      {failed ? (
        <State
          kind="tunnel"
          title={failure === "gone" ? "Tunnel not found" : "Couldn’t load"}
          detail={<ErrorMessage error={failed} />}
        />
      ) : !tunnel || !web ? (
        <State kind="tunnel" {...connecting} />
      ) : !routing(tunnel) ? (
        <State kind="tunnel" title="Tunnel paused" detail="Resume the tunnel to see its requests." />
      ) : !route ? (
        <State
          kind="tunnel"
          title="No web address"
          detail="Requests are recorded for http and https services. This tunnel has none."
        />
      ) : (
        <Inspector
          key={route.id}
          scope={{ kind: "tunnel", resource: tunnel.id, route: route.id }}
          machineId={tunnel.created_by_host_id}
          address={["exact", "managed_exact"].includes(route.host_match.type) ? urlOf(routeAddress(route)) : ""}
          routing
          stillRouting={async () => routing((await query.refetch()).data)}
          routeFilter={
            web.length > 1
              ? {
                  key: "route",
                  label: "Address",
                  value: route.id,
                  options: Object.fromEntries(web.map((each) => [each.id, routeAddress(each)])),
                  onChange: (value) => setPicked(value ?? ""),
                  required: true,
                }
              : undefined
          }
        />
      )}
    </Frame>
  )
}

function State({
  kind,
  title,
  detail,
  children,
}: {
  kind: Kind
  title: string
  detail: React.ReactNode
  children?: React.ReactNode
}) {
  return (
    <Empty className="py-16" data-inspector-state={title}>
      <EmptyHeader>
        <EmptyTitle>{title}</EmptyTitle>
        <EmptyDescription>{detail}</EmptyDescription>
      </EmptyHeader>
      {children ?? (
        <Button variant="outline" size="sm" render={<Link href={`/${kind}s`} />} nativeButton={false}>
          All {kind}s
        </Button>
      )}
    </Empty>
  )
}

const phaseText = (machine: string, kind: Kind): Record<Exclude<ChannelPhase, "ready">, [string, string]> => ({
  connecting: ["Connecting", `Opening an encrypted connection to ${machine}…`],
  reconnecting: ["Connection lost", `Reconnecting to ${machine}…`],
  offline: ["Machine offline", `${machine} isn’t connected. Retrying…`],
  denied: ["Not allowed", `You need inspect access. Ask the ${kind}’s owner.`],
  update: ["Machine needs an update", `Update Paperboat on ${machine} to inspect its ${kind}s.`],
  gone: [kind === "preview" ? "Preview not found" : "Tunnel not found", `This ${kind} no longer exists.`],
})

/** The status the visitor got: 502 when the service didn’t answer, 0 for a private connection. */
const statusOf = (record: Capture) =>
  record.response_status || (record.error_code === "opaque_native_connection" ? 0 : 502)

function Inspector({
  scope,
  machineId,
  address,
  routing,
  stillRouting,
  routeFilter,
}: {
  scope: InspectorScope
  machineId: string
  /** Where to open it; empty when the route answers many hostnames. */
  address: string
  /** The server grants inspection only while it routes: a refusal meanwhile means 'wait', not 'not allowed'. */
  routing: boolean
  /** Reads `routing` again: a refusal right after a restart or a stop is that, not a lost right. */
  stillRouting: () => Promise<boolean>
  routeFilter?: ListFilter
}) {
  const { kind } = scope
  const machine = useMachine(machineId).data?.alias || "the machine"
  const phases = phaseText(machine, kind)
  const waiting = `Reconnecting to ${machine}… Requests appear again when it’s back.`
  const channel = useInspectorChannel(scope, machineId, stillRouting)
  const [paused, setPaused] = useState(false)
  const feed = useCaptureFeed(channel, scope, paused)
  const [picked, setPicked] = useState("")
  const [first, setFirst] = useState("")
  const [method, setMethod] = useShellState<string>("tunnels/inspector-page.tsx:method")
  const [status, setStatus] = useShellState<string>("tunnels/inspector-page.tsx:status")
  const [response, setResponse] = useShellState<string>("tunnels/inspector-page.tsx:response")
  const [request, setRequest] = useShellState<string>("tunnels/inspector-page.tsx:request")
  const [slower, setSlower] = useShellState<string>("tunnels/inspector-page.tsx:slower")
  const [search, setSearch] = useShellState("tunnels/inspector-page.tsx:search", "")
  const text = useDeferredValue(search.trim())
  const [clearing, setClearing] = useShellState("tunnels/inspector-page.tsx:clearing", false)
  // Until one is picked the newest request at that moment is shown; it stays while others arrive.
  if (feed.records.length > 0 && !feed.records.some((record) => record.id === first)) setFirst(feed.records[0].id)

  // Final states replace the page; while reconnecting the last list stays visible under a notice.
  if (!routing && channel.phase !== "ready" && feed.records.length === 0)
    return <State kind={kind} title={`Waiting for the ${kind}`} detail={waiting} />
  if (
    channel.phase !== "ready" &&
    (feed.records.length === 0 || ["denied", "update", "gone"].includes(channel.phase))
  ) {
    const [title, detail] = phases[channel.phase]
    return (
      <State
        kind={kind}
        title={title}
        detail={channel.phase === "denied" && channel.message ? channel.message : detail}
      />
    )
  }

  const matches = captureMatcher(text)
  const shown = feed.records.filter(
    (record) =>
      (!method || record.method === method) &&
      (!status ||
        (status === "none"
          ? !record.response_status && statusOf(record) > 0
          : String(statusOf(record)).startsWith(status[0]))) &&
      (!response || record.response_bytes > Number(response)) &&
      (!request || record.request_bytes > Number(request)) &&
      (!slower || durationMs(record) > Number(slower)) &&
      matches(record),
  )
  const filtered = Boolean(method || status || slower || response || request || text)
  const pickedRecord = feed.records.find((record) => record.id === picked)
  /** Narrowing the list lets go of the picked request, so what is open is one of those listed. */
  const narrow =
    <T,>(set: (value: T) => void) =>
    (value: T) => {
      setPicked("")
      set(value)
    }

  const policy = async (enabled: boolean, bodies: boolean) => {
    try {
      await feed.setPolicy(enabled, bodies)
    } catch (error) {
      errorToast("Couldn’t change capture", error)
    }
  }
  const replay = async (id: string, edit?: ReplayEdit) => {
    const { replay_record_id } = await feed.replay(id, edit)
    if (replay_record_id) setPicked(replay_record_id)
  }

  return (
    <section className="flex flex-col gap-3" data-inspector-phase={channel.phase} data-capture={feed.capture}>
      {channel.phase !== "ready" && (
        <p className="text-sm text-muted-foreground" role="status">
          {routing ? phases[channel.phase][1] : waiting}
        </p>
      )}
      <div className={pickedRecord ? "max-lg:hidden" : undefined}>
        <ListToolbar
          search={{ value: search, onChange: narrow(setSearch), placeholder: "Search path, headers, body" }}
          filters={[
            ...(routeFilter ? [routeFilter] : []),
            {
              key: "method",
              label: "Method",
              value: method,
              options: Object.fromEntries(METHODS.map((name) => [name, name])),
              onChange: narrow(setMethod),
            },
            { key: "status", label: "Status", value: status, options: STATUSES, onChange: narrow(setStatus) },
            { key: "duration", label: "Duration", value: slower, options: DURATIONS, onChange: narrow(setSlower) },
            { key: "response", label: "Response size", value: response, options: SIZES, onChange: narrow(setResponse) },
            { key: "request", label: "Request size", value: request, options: SIZES, onChange: narrow(setRequest) },
          ]}
          summary={filtered ? `${shown.length} of ${feed.records.length}` : undefined}
        >
          {channel.canReplay && (
            <div className="flex items-center gap-2 text-sm sm:gap-3">
              <label className="flex items-center gap-1.5">
                <Switch checked={feed.capture === "on"} onCheckedChange={(on) => void policy(on, feed.bodies)} />
                Capture
              </label>
              <label
                className="flex items-center gap-1.5"
                title="Keep request and response bodies on the machine; needed to replay"
              >
                <Switch
                  checked={feed.bodies}
                  disabled={feed.capture !== "on"}
                  onCheckedChange={(on) => void policy(true, on)}
                />
                Bodies
              </label>
            </div>
          )}
          <Button
            variant="outline"
            size="lg"
            aria-label={paused ? "Resume" : "Pause"}
            onClick={() => setPaused(!paused)}
          >
            {paused ? <PlayIcon /> : <PauseIcon />}
            <span className="max-sm:hidden">{paused ? "Resume" : "Pause"}</span>
          </Button>
          {channel.canReplay && (
            <Button variant="outline" size="lg" aria-label="Clear" onClick={() => setClearing(true)}>
              <TrashIcon />
              <span className="max-sm:hidden">Clear</span>
            </Button>
          )}
        </ListToolbar>
      </div>
      {feed.missed > 0 && (
        <p className="text-xs text-muted-foreground" data-inspector-missed>
          {feed.missed} {feed.missed === 1 ? "request wasn’t" : "requests weren’t"} recorded: too many ran at once. All
          were answered.
        </p>
      )}
      {feed.capture === "off" && feed.records.length === 0 ? (
        <State
          kind={kind}
          title="Capture is off"
          detail={
            channel.canReplay
              ? `Requests are kept in memory on ${machine}, for up to 24 hours. Paperboat’s servers never store them.`
              : `Ask the ${kind}’s owner to turn on capture.`
          }
        >
          {channel.canReplay && (
            <Button size="sm" onClick={() => void policy(true, true)}>
              Turn on capture
            </Button>
          )}
        </State>
      ) : feed.records.length === 0 && feed.open.length === 0 ? (
        <p className="py-16 text-center text-sm text-muted-foreground" data-inspector-state="No requests yet">
          No requests yet.{" "}
          {!address ? (
            "They appear here as they arrive."
          ) : (
            <>
              Open{" "}
              <a href={address} target="_blank" rel="noopener" className="text-foreground underline underline-offset-4">
                {hostOf(address)}
              </a>{" "}
              to see them here.
            </>
          )}
        </p>
      ) : (
        <Panes
          machine={machine}
          open={filtered ? [] : feed.open}
          shown={shown}
          picked={pickedRecord}
          first={shown.find((record) => record.id === first) ?? shown[0]}
          onSelect={setPicked}
          load={feed.load}
          onReplay={channel.canReplay ? replay : undefined}
        />
      )}
      <ConfirmAction
        open={clearing}
        onOpenChange={setClearing}
        title="Clear captured requests?"
        description={`Every captured request for ${kind === "preview" ? "this preview" : hostOf(address) || "this address"} is deleted from the machine.`}
        action="Clear"
        pending="Clearing…"
        mutation={{ mutationFn: feed.clear, onSuccess: () => setPicked("") }}
      />
    </section>
  )
}

/** The list with the picked request beside it; on a small screen the picked request takes the list's place. */
function Panes({
  machine,
  open,
  shown,
  picked,
  first,
  onSelect,
  load,
  onReplay,
}: {
  machine: string
  open: OpenRequest[]
  shown: Capture[]
  picked?: Capture
  first?: Capture
  onSelect: (id: string) => void
  load: (id: string) => Promise<Capture>
  onReplay?: Replay
}) {
  const current = picked ?? first
  return (
    <div className="grid items-start gap-6 lg:grid-cols-[minmax(0,11fr)_minmax(0,9fr)]">
      <div className={`max-h-[calc(100dvh-11rem)] overflow-auto lg:sticky lg:top-4 ${picked ? "max-lg:hidden" : ""}`}>
        <table className="w-full table-fixed text-sm tabular-nums" data-inspector-list>
          <colgroup>
            <col className="w-20" />
            <col />
            <col className="w-14" />
            <col className="hidden w-18 md:table-column" />
            <col className="hidden w-18 sm:table-column" />
            <col className="hidden w-20 md:table-column" />
          </colgroup>
          <thead className="sticky top-0 border-b border-divider bg-background text-left text-xs text-muted-foreground">
            <tr className="[&>th]:h-8 [&>th]:px-2 [&>th]:font-normal [&>th:first-child]:pl-3 [&>th:last-child]:pr-3">
              <th>Method</th>
              <th>Path</th>
              <th>Status</th>
              <th className="hidden text-right md:table-cell">Size</th>
              <th className="hidden text-right sm:table-cell">Duration</th>
              <th className="hidden text-right md:table-cell">Time</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-divider border-b border-divider">
            {open.map((request) => (
              <OpenRow key={request.id} request={request} />
            ))}
            {shown.map((record) => (
              <CaptureRow
                key={record.id}
                record={record}
                selected={record.id === current?.id}
                onSelect={() => onSelect(record.id)}
              />
            ))}
          </tbody>
        </table>
        {shown.length === 0 && open.length === 0 && (
          <p className="py-12 text-center text-sm text-muted-foreground">No requests match</p>
        )}
      </div>
      {current && (
        <div className={`min-w-0 ${picked ? "" : "max-lg:hidden"}`}>
          <CaptureDetail
            key={current.id}
            record={current}
            machine={machine}
            load={load}
            onReplay={onReplay}
            onBack={() => onSelect("")}
          />
        </div>
      )}
    </div>
  )
}
