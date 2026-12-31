"use client"

import { PauseIcon, PlayIcon, RecordIcon, TextAlignLeftIcon, TrashIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useCallback, useDeferredValue, useEffect, useMemo, useRef, useState } from "react"
import { toast } from "sonner"
import { useApiQuery, useMachine } from "@/lib/api"
import { withReplays, type ReplayEdit } from "@/lib/inspector/capture"
import { pageFailure, useInspectorChannel, type ChannelPhase, type InspectorScope } from "@/lib/inspector/channel"
import type { Draft } from "@/lib/inspector/edit"
import { useCaptureFeed, type Capture, type OpenRequest } from "@/lib/inspector/feed"
import { harOf } from "@/lib/inspector/har"
import { captureMatcher } from "@/lib/inspector/search"
import {
  hostOf,
  isRouting,
  isTemporary,
  routesQuery,
  tunnelQuery,
  urlOf,
  type Tunnel,
  type TunnelRoute,
} from "@/lib/tunnels"
import { CaptureDetail, exportEntries, type DetailTab } from "@/components/tunnels/inspector-detail"
import { CaptureList, LoadingCaptures } from "@/components/tunnels/inspector-list"
import { durationMs } from "@/components/tunnels/inspector-result"
import { InspectorSearch } from "@/components/tunnels/inspector-search"
import type { Secrets } from "@/components/tunnels/inspector-signature"
import { ConfirmAction, ListToolbar, UrlScope, useUrlFilter } from "@/components/list-toolbar"
import type { ListFilter } from "@/components/filters"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { Button } from "@/components/button"
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty"
import { KeptPart, KeptWidth } from "@/components/kept"
import { useCount } from "@/lib/last-count"
import { useLoadWhenIdle } from "@/lib/load-later"
import { loadJsonTree } from "@/components/tunnels/inspector-body"
import { routeHost } from "@/components/tunnels/tunnel-hostnames"
import { isOver } from "@/components/tunnels/tunnel-status"
import { useNow } from "@/lib/use-now"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { RowMenuButton, type Entry } from "@/components/row-menus"
import { count } from "@/lib/format"
import { useShellState } from "@/lib/use-shell-state"

const SIZES = { "10000": "Over 10 KB", "100000": "Over 100 KB", "1000000": "Over 1 MB", "10000000": "Over 10 MB" }
const DURATIONS = { "100": "Over 100 ms", "500": "Over 500 ms", "1000": "Over 1 s", "5000": "Over 5 s" }

/** Requests: what reached a tunnel, live (PLAN F17). */
export function InspectorPage({ id }: { /** Undefined in the static shell. */ id?: string }) {
  if (!id)
    return (
      <Frame id="">
        <Connecting {...connecting} />
      </Frame>
    )
  return (
    <UrlScope>
      <TunnelInspector id={id} />
    </UrlScope>
  )
}

function Frame({ id, name, children }: { id: string; name?: string; children: React.ReactNode }) {
  return (
    <>
      <PageHeader>
        <CrumbLink href="/tunnels">Tunnels</CrumbLink>
        {name ? (
          <CrumbLink href={`/tunnels/${encodeURIComponent(id)}`}>
            <KeptWidth name="crumb">{name}</KeptWidth>
          </CrumbLink>
        ) : (
          <KeptWidth name="crumb" className="h-3 w-24" />
        )}
        <Crumb>Requests</Crumb>
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-4 px-4 py-4 md:px-8 md:py-6">{children}</main>
    </>
  )
}

// What comes next is the connecting state, so the page loads as it.
const connecting = { title: "Connecting", detail: "Opening an encrypted connection to the machine…" }

const routing = (tunnel?: Tunnel) =>
  Boolean(tunnel && (isTemporary(tunnel) ? isRouting(tunnel) : tunnel.desired_state === "active"))

const routeAddress = (route: TunnelRoute) => `${routeHost(route)}${route.path_prefix ?? ""}`

/** A tunnel's requests are kept per route: with several, the toolbar picks the address. */
function TunnelInspector({ id }: { id: string }) {
  useLoadWhenIdle(loadJsonTree)
  const now = useNow(10_000)
  const query = useApiQuery(tunnelQuery(id))
  const routes = useApiQuery({ ...routesQuery(id), enabled: Boolean(query.data && !query.data.lease) })
  const [picked, setPicked] = useUrlFilter("route", "")
  const tunnel = query.data
  const web = routes.data?.filter((route) => route.protocol === "http" && route.desired_state === "active")
  const route = web?.find((each) => each.id === picked) ?? web?.[0]
  const stillRouting = async () => routing((await query.refetch()).data)
  const failure = pageFailure(query)
  const failed = failure ? query.error : routes.isError && !routes.data ? routes.error : null
  return (
    <Frame id={id} name={tunnel?.name}>
      {failed ? (
        <State
          title={failure === "gone" ? "Tunnel not found" : "Couldn’t load"}
          detail={<ErrorMessage error={failed} />}
        />
      ) : tunnel && isOver(tunnel, now) ? (
        <State title="Tunnel ended" detail="It has ended. Create a new one to inspect requests." />
      ) : tunnel && isTemporary(tunnel) ? (
        <Inspector
          scope={{ resource: tunnel.id, route: tunnel.lease.route_id }}
          machineId={tunnel.created_by_host_id}
          address={tunnel.stable_endpoint}
          routing={isRouting(tunnel)}
          stillRouting={stillRouting}
        />
      ) : !tunnel || !web ? (
        <Connecting {...connecting} />
      ) : tunnel.desired_state !== "active" ? (
        <State title="Tunnel paused" detail="Resume the tunnel to see its requests." />
      ) : !route ? (
        <State
          title="No web address"
          detail="Requests are recorded for http and https services. This tunnel has none."
        />
      ) : (
        <Inspector
          key={route.id}
          scope={{ resource: tunnel.id, route: route.id }}
          machineId={tunnel.created_by_host_id}
          address={["exact", "managed_exact"].includes(route.host_match.type) ? urlOf(routeAddress(route)) : ""}
          routing
          stillRouting={stillRouting}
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

function State({ title, detail, children }: { title: string; detail: React.ReactNode; children?: React.ReactNode }) {
  return (
    <Empty className="py-16" data-inspector-state={title}>
      <EmptyHeader>
        <EmptyTitle>{title}</EmptyTitle>
        <EmptyDescription>{detail}</EmptyDescription>
      </EmptyHeader>
      {children ?? (
        <Button variant="outline" render={<Link href="/tunnels" />} nativeButton={false}>
          All tunnels
        </Button>
      )}
    </Empty>
  )
}

const filterLabels = { duration: "Duration", response: "Response size", request: "Request size" }

/** The connection being opened: the list as it was the last time, or a line that says so. */
function Connecting({ title, detail }: { title: string; detail: string }) {
  const rows = useCount("requests", undefined)
  // As long as the address that was picked, where there are several.
  const address = useCount("address", undefined)
  if (!rows) return <State title={title} detail={detail} />
  return (
    <section className="flex flex-col gap-3" data-inspector-state={title}>
      <p role="status" className="sr-only">
        {detail}
      </p>
      <div inert className="contents">
        <ListToolbar
          searchField={<InspectorSearch value="" onChange={() => {}} records={[]} />}
          filters={[
            ...(address ? [{ key: "route", label: "Address", value: "any", required: true }] : []),
            ...Object.entries(filterLabels).map(([key, label]) => ({ key, label, value: undefined })),
          ].map((filter) => ({ ...filter, options: { any: "\u2007".repeat(address) }, onChange: () => {} }))}
        >
          <Button variant="outline" size="lg" aria-label="Pause">
            <PauseIcon />
            <span className="max-sm:hidden">Pause</span>
          </Button>
          <RowMenuButton label="More for all requests" entries={[]} />
        </ListToolbar>
        <div className={panes}>
          <div className={listPane}>
            <LoadingCaptures rows={rows} />
          </div>
          <div className="min-w-0 max-lg:hidden lg:pl-5">
            <KeptPart name="detail" />
          </div>
        </div>
      </div>
    </section>
  )
}

const phaseText = (machine: string): Record<Exclude<ChannelPhase, "ready">, [string, string]> => ({
  connecting: ["Connecting", `Opening an encrypted connection to ${machine}…`],
  reconnecting: ["Connection lost", `Reconnecting to ${machine}…`],
  offline: ["Machine offline", `${machine} isn’t connected. Retrying…`],
  denied: ["Not allowed", `You need inspect access. Ask the tunnel’s owner.`],
  update: ["Machine needs an update", `Update Paperboat on ${machine} to inspect its tunnels.`],
  gone: ["Tunnel not found", "This tunnel no longer exists."],
})

/** Hands the captures to the browser as a file; nothing of them goes anywhere else. */
function exportHar(records: Capture[], secrets: boolean) {
  const version = process.env.NEXT_PUBLIC_SENTRY_RELEASE || "dev"
  const file = new Blob([JSON.stringify(harOf(records, version, secrets), null, 2)], { type: "application/json" })
  const link = document.createElement("a")
  link.href = URL.createObjectURL(file)
  link.download = records.length === 1 ? "request.har" : "requests.har"
  link.click()
  setTimeout(() => URL.revokeObjectURL(link.href), 60_000)
  toast.success(`Exported ${count(records.length, "request", "requests")}`, {
    description: secrets
      ? "It has every cookie, token and signature. Share it with care."
      : "Sign-in, cookies, signatures and secrets in addresses were removed. Bodies weren’t changed.",
  })
}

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
  const machine = useMachine(machineId).data?.alias || "the machine"
  const phases = phaseText(machine)
  const waiting = `Reconnecting to ${machine}… Requests appear again when it’s back.`
  const channel = useInspectorChannel(scope, machineId, stillRouting)
  const [paused, setPaused] = useState(false)
  const feed = useCaptureFeed(channel, scope, paused)
  const [picked, setPicked] = useState("")
  const [first, setFirst] = useState("")
  const [tab, setTab] = useState<DetailTab>("response")
  // Edits in progress by request: another row can be looked at meanwhile, and the request may leave the list.
  const [drafts, setDrafts] = useState<Record<string, Draft>>({})
  const [secrets, setSecrets] = useState<Secrets>({})
  const [response, setResponse] = useShellState<string>("tunnels/inspector-page.tsx:response")
  const [request, setRequest] = useShellState<string>("tunnels/inspector-page.tsx:request")
  const [slower, setSlower] = useShellState<string>("tunnels/inspector-page.tsx:slower")
  const [search, setSearch] = useShellState("tunnels/inspector-page.tsx:search", "")
  const text = useDeferredValue(search.trim())
  const [clearing, setClearing] = useShellState("tunnels/inspector-page.tsx:clearing", false)
  const now = useNow(10_000)
  const { records, load } = feed
  useCount("address", routeFilter ? address.length : 0)
  // Connected, but the machine has not said yet what there is.
  const reading = feed.capture === "unknown" && !feed.refusal
  useCount("requests", channel.phase === "ready" && !reading ? Math.min(records.length, 20) : undefined)
  // Only a filter by time has to look at every request again as time passes.
  const clock = /(^|\s)(after|before):/i.test(text) ? now : 0
  const shown = useMemo(() => {
    const matches = captureMatcher(text, clock)
    return records.filter(
      (record) =>
        (!response || record.response_bytes > Number(response)) &&
        (!request || record.request_bytes > Number(request)) &&
        (!slower || durationMs(record) > Number(slower)) &&
        matches(record),
    )
  }, [records, text, clock, response, request, slower])
  /** The request on screen, for what ends after it was left. */
  const shownId = useRef("")
  const select = useCallback((id: string) => {
    setPicked(id)
    setTab((current) => (current === "compare" ? "response" : current))
  }, [])
  const pickedRecord = records.find((record) => record.id === picked) ?? drafts[picked]?.record
  const current = pickedRecord ?? shown.find((record) => record.id === first) ?? shown[0]
  useEffect(() => {
    shownId.current = current?.id ?? ""
  }, [current?.id])
  // Until one is picked the newest request at that moment is shown; it stays while others arrive.
  if (feed.records.length > 0 && !feed.records.some((record) => record.id === first)) setFirst(feed.records[0].id)

  // Final states replace the page; while reconnecting the last list stays visible under a notice.
  if (!routing && channel.phase !== "ready" && feed.records.length === 0)
    return <State title="Waiting for the tunnel" detail={waiting} />
  if (
    channel.phase !== "ready" &&
    (feed.records.length === 0 || ["denied", "update", "gone"].includes(channel.phase))
  ) {
    const [title, detail] = phases[channel.phase]
    if (channel.phase === "connecting") return <Connecting title={title} detail={detail} />
    return <State title={title} detail={channel.phase === "denied" && channel.message ? channel.message : detail} />
  }

  if (reading && feed.records.length === 0) return <Connecting title="Connecting" detail={phases.connecting[1]} />

  const filtered = Boolean(slower || response || request || text)
  /** Narrowing the list lets go of the picked request, so what is open is one of those listed; an edit stays open. */
  const narrow =
    <T,>(set: (value: T) => void) =>
    (value: T) => {
      setPicked((id) => (drafts[id] ? id : ""))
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
    const { replay_record_id, loaded } = await feed.replay(id, edit)
    if (!replay_record_id) {
      toast.success("Replayed", { description: "Its answer couldn’t be kept to show here." })
      return
    }
    setDraft(id)
    if (!loaded) {
      toast.success("Replayed", { description: "It appears in the list once it’s loaded." })
      return
    }
    toast.success("Replayed")
    // Someone who went on to another request meanwhile stays there.
    if (shownId.current !== id) return
    setPicked(replay_record_id)
    setTab("compare")
    // The button that had the focus is gone with the edit: the tab that shows the outcome takes it.
    requestAnimationFrame(() => document.getElementById("request-tab-compare")?.focus())
  }
  const setDraft = (id: string, draft?: Draft) => {
    if (draft) setPicked(id)
    setDrafts((current) => {
      const next = { ...current }
      if (draft) next[id] = draft
      else delete next[id]
      return next
    })
  }
  const back = () => {
    setPicked("")
    requestAnimationFrame(() =>
      document.querySelector<HTMLElement>(`[data-capture-id="${CSS.escape(picked)}"] button`)?.focus(),
    )
  }
  const menu: Entry[] = [
    ...(channel.canReplay
      ? ([
          {
            kind: "check",
            label: "Capture",
            icon: RecordIcon,
            checked: feed.capture === "on",
            disabled: false,
            onChange: (on) => void policy(on, feed.bodies),
          },
          {
            kind: "check",
            label: "Bodies",
            icon: TextAlignLeftIcon,
            checked: feed.bodies,
            disabled: feed.capture !== "on",
            onChange: (on) => void policy(true, on),
          },
          { kind: "separator" },
        ] satisfies Entry[])
      : []),
    ...exportEntries((withSecrets) => exportHar(shown, withSecrets)).map((entry) => ({
      ...entry,
      disabled: shown.length === 0,
    })),
    ...(channel.canReplay
      ? ([
          { kind: "separator" },
          { kind: "item", label: "Clear", icon: TrashIcon, destructive: true, onSelect: () => setClearing(true) },
        ] satisfies Entry[])
      : []),
  ]

  return (
    <section
      className="flex flex-col gap-3"
      data-inspector-phase={channel.phase}
      data-capture={feed.capture}
      data-can-replay={channel.canReplay}
    >
      {/* The first connection brings the list back that was here before: nothing is lost that has to be said. */}
      {channel.phase !== "ready" && channel.phase !== "connecting" && (
        <p className="text-sm text-muted-foreground" role="status">
          {routing ? phases[channel.phase][1] : waiting}
        </p>
      )}
      <div className={pickedRecord ? "max-lg:hidden" : undefined}>
        <ListToolbar
          searchField={<InspectorSearch value={search} onChange={narrow(setSearch)} records={records} />}
          filters={[
            ...(routeFilter ? [routeFilter] : []),
            {
              key: "duration",
              label: filterLabels.duration,
              value: slower,
              options: DURATIONS,
              onChange: narrow(setSlower),
            },
            {
              key: "response",
              label: filterLabels.response,
              value: response,
              options: SIZES,
              onChange: narrow(setResponse),
            },
            {
              key: "request",
              label: filterLabels.request,
              value: request,
              options: SIZES,
              onChange: narrow(setRequest),
            },
          ]}
          summary={filtered ? `${shown.length} of ${feed.records.length}` : undefined}
        >
          <Button
            variant="outline"
            size="lg"
            aria-label={paused ? "Resume" : "Pause"}
            onClick={() => setPaused(!paused)}
          >
            {paused ? <PlayIcon /> : <PauseIcon />}
            <span className="max-sm:hidden">{paused ? "Resume" : "Pause"}</span>
          </Button>
          <RowMenuButton label="More for all requests" entries={menu} />
        </ListToolbar>
      </div>
      {channel.phase === "ready" && feed.refusal && (
        <p
          className="text-sm text-muted-foreground sm:truncate"
          role="status"
          title={feed.refusal}
          data-inspector-refusal
        >
          {feed.refusal}
        </p>
      )}
      {feed.missed > 0 && (
        <p className="text-xs text-muted-foreground" data-inspector-missed>
          {feed.missed} {feed.missed === 1 ? "request wasn’t" : "requests weren’t"} recorded: too many ran at once. All
          were answered.
        </p>
      )}
      {feed.capture === "off" && feed.records.length === 0 ? (
        <State
          title="Capture is off"
          detail={
            channel.canReplay
              ? `Requests are kept in memory on ${machine}, for up to 24 hours. No server stores them.`
              : "Ask the tunnel’s owner to turn on capture."
          }
        >
          {channel.canReplay && <Button onClick={() => void policy(true, true)}>Turn on capture</Button>}
        </State>
      ) : feed.records.length === 0 && feed.open.length === 0 ? (
        // While reads are refused nobody knows whether there are any.
        !feed.refusal && (
          <p className="py-16 text-center text-sm text-muted-foreground" data-inspector-state="No requests yet">
            No requests yet.{" "}
            {!address ? (
              "They appear here as they arrive."
            ) : (
              <>
                Open{" "}
                <a
                  href={address}
                  target="_blank"
                  rel="noopener"
                  className="text-foreground underline underline-offset-4"
                >
                  {hostOf(address)}
                </a>{" "}
                to see them here.
              </>
            )}
          </p>
        )
      ) : (
        <Panes open={filtered ? [] : feed.open} shown={shown} picked={pickedRecord} current={current} onSelect={select}>
          {current && (
            <CaptureDetail
              key={current.id}
              record={current}
              pair={pairOf(current, records)}
              tab={tab}
              onTab={setTab}
              draft={drafts[current.id]}
              onDraft={setDraft}
              secrets={secrets}
              onSecrets={setSecrets}
              machine={machine}
              load={load}
              onReplay={channel.canReplay ? replay : undefined}
              onExport={exportHar}
              onBack={back}
            />
          )}
        </Panes>
      )}
      <ConfirmAction
        open={clearing}
        onOpenChange={setClearing}
        title="Clear captured requests?"
        description={`Every captured request for ${hostOf(address) || "this tunnel"} is deleted from the machine.`}
        action="Clear"
        pending="Clearing…"
        mutation={{
          mutationFn: feed.clear,
          onSuccess: () => {
            setPicked("")
            setDrafts({})
          },
        }}
      />
    </section>
  )
}

/** What Compare shows for a request: a replay with its original, an original with its newest replay. */
function pairOf(record: Capture, records: Capture[]) {
  const original = record.replay_of ? records.find((each) => each.id === record.replay_of) : record
  const replay = record.replay_of ? record : records.find((each) => each.replay_of === record.id)
  return original && replay && { original, replay }
}

const panes = "grid items-start lg:grid-cols-[20rem_minmax(0,1fr)] xl:grid-cols-[24rem_minmax(0,1fr)]"
const listPane = "max-h-[calc(100dvh-11rem)] overflow-auto lg:sticky lg:top-4 lg:min-h-80 lg:border-r lg:border-divider"

/** The list with the picked request beside it; on a small screen the picked request takes the list's place. */
function Panes({
  open,
  shown,
  picked,
  current,
  onSelect,
  children,
}: {
  open: OpenRequest[]
  shown: Capture[]
  picked?: Capture
  current?: Capture
  onSelect: (id: string) => void
  children: React.ReactNode
}) {
  const rows = useMemo(() => withReplays(shown), [shown])
  return (
    <div className={panes}>
      <div className={`${listPane} ${picked ? "max-lg:hidden" : ""}`}>
        <CaptureList open={open} rows={rows} selected={current?.id} onSelect={onSelect} />
      </div>
      <div className={`min-w-0 lg:pl-5 ${picked ? "" : "max-lg:hidden"}`}>
        <KeptPart name="detail">{children ?? null}</KeptPart>
      </div>
    </div>
  )
}
