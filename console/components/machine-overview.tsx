"use client"

import { KeptPlaceholders } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"
import { phoneAddress } from "@/lib/machine-addresses"
import { CaretDownIcon, HardDrivesIcon } from "@phosphor-icons/react"
import { useEffect, useState } from "react"
import {
  useOwnerName,
  edgesQuery,
  machineLatencyQuery,
  useApiQuery,
  type Machine,
  type MachineLatency,
} from "@/lib/api"
import { formatPlatform } from "@/lib/format"
import { answersWithin, keepAwakeNote } from "@/lib/keep-awake"
import { IpDetails, LastSeenDetail, MachineAddressDetail } from "@/components/machine-address"
import { Time } from "@/components/time"
import { useLastCount } from "@/lib/last-count"
import { cn } from "@/lib/utils"
import { Detail } from "@/components/detail"
import { DangerZone } from "@/components/machine-identity"
import { FrontDesk, FrontDeskTip } from "@/components/front-desk"
import { useFeature } from "@/lib/features"
import { InfoTip } from "@/components/info-tip"
import { useCurrentMachine, useMachineLoading } from "@/components/machine-shell"
import { machineVersion } from "@/components/machine-status"
import { StatusDot, WithDot } from "@/components/status-dot"
import { MachineUpdate, UpdateAttention, updateNeedsAttention } from "@/components/machine-update"
import { useKeepAwake } from "@/components/machine-actions"
import { Skeleton } from "@/components/ui/skeleton"
import { DangerRow, DangerZone as DangerZonePanel, SectionHeading } from "@/components/section"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/dropdown-menu"

export function MachineOverview() {
  const machine = useCurrentMachine()
  const owner = useOwnerName(machine)
  const version = machineVersion(machine)
  const loading = useMachineLoading()
  // Which of the rows this machine has (it need not have an owner, an address or tags), a bit each, for the next time.
  const has: Record<string, unknown> = {
    // Its name follows a moment later.
    Owner: machine.owner_team_id || machine.owner_account,
    "Computer IP": machine.assigned_ip,
    "App IP": phoneAddress(machine.assigned_ip),
    OS: machine.platform,
    Version: version,
    "Keep awake": machine.availability,
    "Home folder": machine.workspace_root,
    Added: machine.enrolled_at,
    "Last seen": machine.online || machine.last_seen_at,
    Tags: machine.tags?.length,
  }
  const bits = Object.values(has).reduce<number>((sum, value, bit) => sum + (value ? 1 << bit : 0), 0)
  const last = useLastCount("details:{machine}", loading ? undefined : bits)
  if (loading)
    return (
      <OverviewSkeleton
        labels={detailLabels.filter((label) => {
          const bit = Object.keys(has).indexOf(label)
          return bit < 0 || (last === undefined ? label !== "Tags" : last & (1 << bit))
        })}
      />
    )

  return (
    <div className="flex flex-col gap-10">
      <UpdateAttention machine={machine} />
      <Section title="Details">
        <dl className={detailsGrid}>
          <Detail label="Name">{machine.alias}</Detail>
          {Boolean(has.Owner) && <Detail label="Owner">{owner ?? <TextSkeleton className="w-32" />}</Detail>}
          <Detail label="Address" control>
            <MachineAddressDetail machine={machine} />
          </Detail>
          <IpDetails machine={machine} />
          {machine.platform && (
            <Detail label="OS">
              {formatPlatform(machine.platform)} {machine.architecture}
            </Detail>
          )}
          {version && (
            <Detail label="Version">
              <span className="flex min-w-0 items-center gap-1.5">
                <span className="min-w-0 truncate font-mono text-code" title={version}>
                  {version}
                </span>
                <MachineUpdate machine={machine} />
                <UpdateHealth machine={machine} />
              </span>
            </Detail>
          )}
          {machine.availability && (
            <Detail label="Keep awake">
              <KeepAwake machine={machine} />
            </Detail>
          )}
          <Detail label="Front desk" tip={<FrontDeskTip />} control>
            <FrontDesk />
          </Detail>
          {machine.workspace_root && (
            <Detail label="Home folder" mono copy={machine.workspace_root}>
              {machine.workspace_root}
            </Detail>
          )}
          {machine.enrolled_at && (
            <Detail label="Added">
              <Time iso={machine.enrolled_at} />
            </Detail>
          )}
          <LastSeenDetail machine={machine} />
          {machine.tags && machine.tags.length > 0 && <Detail label="Tags">{machine.tags.join(", ")}</Detail>}
          <Detail label="Machine ID" mono copy={machine.id}>
            {machine.id}
          </Detail>
        </dl>
      </Section>
      <Network />
      <DangerZone machine={machine} />
    </div>
  )
}

/** The loaded Overview's grid, edge cards and danger zone, with placeholders for the values. */
function OverviewSkeleton({ labels }: { labels: string[] }) {
  return (
    <div className="flex flex-col gap-10">
      <Section title="Details">
        <dl className={detailsGrid}>
          {labels.map((label) => (
            <Detail
              key={label}
              label={label}
              tip={label === "Front desk" && <FrontDeskTip />}
              mono={copied.includes(label)}
            >
              {/* What is copied is a button, with a little room around its text. */}
              <TextSkeleton
                line={copied.includes(label) ? "my-1.5" : label === "Front desk" ? "h-8" : ""}
                className="w-32"
              />
            </Detail>
          ))}
        </dl>
      </Section>
      <Network />
      {/* Shown to those who manage the machine, the usual case; Remove works once it loads. */}
      <DangerZonePanel>
        <DangerRow
          title="Remove machine"
          description="It loses access right away and its open sessions end."
          action="Remove"
          disabled
          onAction={() => {}}
        />
      </DangerZonePanel>
    </div>
  )
}

/** Two columns where a value has room: beside the sidebar (md) half a tablet is too narrow for an address or a port. */
const detailsGrid = "grid border-t border-divider sm:gap-x-10 sm:max-md:grid-cols-2 lg:grid-cols-2"

const copied = ["Address", "Computer IP", "App IP", "Home folder", "Machine ID"]

const detailLabels = [
  "Name",
  "Owner",
  "Address",
  "Computer IP",
  "App IP",
  "OS",
  "Version",
  "Keep awake",
  "Front desk",
  "Home folder",
  "Added",
  "Last seen",
  "Tags",
  "Machine ID",
]

/**
 * Only says something when an update was rolled back. Recovery is the panel above; "unknown" (the
 * machine hasn't reported update health) says nothing.
 */
function UpdateHealth({ machine }: { machine: Machine }) {
  const availability = machine.availability
  if (!availability || updateNeedsAttention(machine)) return null
  const rollbacks = availability.update_rollbacks
  if (availability.update_health !== "healthy" || rollbacks === 0) return null
  return (
    <span className="min-w-0 truncate text-muted-foreground">
      · {rollbacks === 1 ? "last update rolled back" : `${rollbacks} updates rolled back`}
    </span>
  )
}

/** How many regions of each kind the machine had (useLastCount). */
const [edgesKey, relaysKey] = ["edges:{machine}", "relays:{machine}"]

/** What the machine measured to the edges and relays it can use; empty until it has reported. */
type Relay = { id: string; name: string; self_hosted?: boolean; connected?: boolean; latency_ms?: number }

/**
 * Where this machine's traffic goes: Paperboat's edge regions (tunnels), your own,
 * and the relay regions used when a direct path is not possible. Times are the machine's best
 * connect time to each region, reported every few minutes, and show a dash until it has reported.
 */
function Network() {
  const machine = useCurrentMachine()
  const { data: edges, isError } = useApiQuery(edgesQuery)
  const loading = useMachineLoading()
  // The loading stand-in's id is not a machine: asking for its latency answers 404.
  const { data: latency, isPending: measuring } = useApiQuery({
    ...machineLatencyQuery(machine.id),
    enabled: !loading,
  })
  const measured = latency?.items
  const silentSince = latency?.relays_silent_since
  const edgeLatency = new Map(
    (measured ?? []).filter((item) => item.role === "edge").map((item) => [item.region, item]),
  )
  // Paperboat's regions, then your own regions the machine measured (their status is not listed here).
  const tiles = [
    ...(edges ?? []).map((edge) => ({ id: edge.id, name: edge.name, status: edge.status as string | undefined })),
    ...[...edgeLatency.values()]
      .filter((item) => item.self_hosted)
      .map((item) => ({ id: item.region, name: item.name, status: undefined })),
  ]
  // The regions this machine is connected to, fastest first. Until that is known (a machine that has not reported yet)
  // every region in service is listed; while it is being asked, placeholders, so tiles do not appear and go.
  const isPending = !isError && (!edges || measuring)
  const used = tiles.filter((tile) => edgeLatency.get(tile.id)?.placement)
  const rtt = (id: string) => edgeLatency.get(id)?.rtt_ms ?? Infinity
  const inService = tiles.filter((tile) => !tile.status || tile.status === "ready")
  const shown = (used.length ? used : inService).toSorted((a, b) => rtt(a.id) - rtt(b.id))
  const relays: Relay[] = (measured ?? [])
    .filter((item) => item.role === "relay")
    .map(({ region, rtt_ms, ...item }) => ({ ...item, id: region, latency_ms: rtt_ms }))
  // As many placeholders as this machine had regions the last time, so what is below stays where it is.
  useLastCount(edgesKey, isPending || isError ? undefined : shown.length)
  useLastCount(relaysKey, measured && relays.length)

  return (
    <Section title="Network">
      <div className="flex flex-col gap-6">
        <div className="flex flex-col gap-2">
          <h3 className="flex items-center gap-1.5 text-xs text-muted-foreground">
            Edge regions
            <InfoTip label="About edge regions">
              Terminals in the browser and tunnels come through these.{" "}
              {used.length > 1 && "The machine stays connected to both."}
            </InfoTip>
          </h3>
          {isPending ? (
            <KeptPlaceholders
              name={edgesKey}
              first={2}
              none={<TextSkeleton className="w-36" />}
              className="grid gap-3 sm:grid-cols-2"
            >
              <EdgeTileSkeleton />
            </KeptPlaceholders>
          ) : shown.length === 0 ? (
            <div className="text-sm text-muted-foreground">
              {isError ? "Couldn’t load regions" : "No regions available"}
            </div>
          ) : (
            <div className="grid gap-3 sm:grid-cols-2">
              {shown.map((tile) => (
                <EdgeTile
                  key={`${edgeLatency.get(tile.id)?.self_hosted ? "own" : "managed"}:${tile.id}`}
                  name={tile.name}
                  status={tile.status}
                  latency={edgeLatency.get(tile.id)?.rtt_ms}
                  selfHosted={edgeLatency.get(tile.id)?.self_hosted}
                />
              ))}
            </div>
          )}
        </div>
        <div className="flex flex-col gap-2">
          <h3 className="flex items-center gap-1.5 text-xs text-muted-foreground">
            Relay regions
            <InfoTip label="About relay regions">Used when your machines can’t reach this machine directly.</InfoTip>
          </h3>
          {relays.length > 0 ? (
            <RelayList relays={relays} />
          ) : measuring ? (
            <KeptPlaceholders
              name={relaysKey}
              first={1}
              none={<TextSkeleton className="w-64" />}
              className="grid gap-x-8 sm:grid-cols-2 lg:grid-cols-3"
            >
              <RelaySkeleton />
            </KeptPlaceholders>
          ) : silentSince ? (
            <p className="text-sm text-muted-foreground">
              No answer from the relays to {machine.alias} since <Time iso={silentSince} />. Check its network and
              firewall.
            </p>
          ) : (
            <p className="text-sm text-muted-foreground">{noRelayTimes(latency?.relays_missing, machine.alias)}</p>
          )}
        </div>
      </div>
    </Section>
  )
}

/** Why a machine has no relay times (the server's relays_missing). */
export function noRelayTimes(why: MachineLatency["relays_missing"], name: string) {
  if (why === "offline") return `No relay times while ${name} is offline.`
  if (why === "no_relay") return `No relay is ready for ${name}.`
  if (why === "signed_out") return `${name} measures relays once somebody who manages it is signed in there.`
  return `No relay times from ${name} in the last hour.`
}

function Hosting({ selfHosted, className }: { selfHosted?: boolean; className?: string }) {
  const ownServer = useFeature("own_accounts")
  return selfHosted ? (
    // Baseline-aligned like plain text: the icon centers itself and stays out of baseline
    // alignment, so the label's baseline is the text's (an icon's baseline is its bottom edge).
    <span className={cn("inline-flex items-baseline gap-1 text-muted-foreground", className)}>
      <HardDrivesIcon className="size-3.5 self-center" />
      <span>Self-hosted</span>
    </span>
  ) : (
    <span className={cn("text-muted-foreground", className)}>{ownServer ? "Global" : "Paperboat"}</span>
  )
}

function EdgeTile({
  name,
  status,
  latency,
  selfHosted,
}: {
  name: string
  /** Absent for your own regions: only their servers' states are known, on the Network page. */
  status?: string
  latency?: number
  selfHosted?: boolean
}) {
  const ready = status === "ready"
  return (
    <div className="surface-pattern flex flex-col gap-3 p-4">
      {/* Fixed height, so a tile with a status word lines up with one without. */}
      <div className="flex h-[1lh] items-center gap-2">
        <WithDot capitals dot={status && <StatusDot online={ready} />}>
          <span className="font-medium trim-cap">{name}</span>
        </WithDot>
        {status && !ready && (
          <span className="text-xs text-muted-foreground trim-cap">
            {status === "draining" ? "Out of service" : "Not reachable"}
          </span>
        )}
      </div>
      <div className="flex items-baseline justify-between text-sm">
        <Hosting selfHosted={selfHosted} />
        <Latency value={latency} className="text-lg" />
      </div>
    </div>
  )
}

/** An edge tile's rows (same markup, so the same height) with placeholders for the words. */
function EdgeTileSkeleton() {
  return (
    <div className="surface-pattern flex flex-col gap-3 p-4">
      <div className="flex h-[1lh] items-center">
        <Skeleton className="h-4 w-20" />
      </div>
      <div className="flex items-baseline justify-between text-sm">
        <TextSkeleton className="w-20" />
        <TextSkeleton line="font-mono text-code text-lg" className="w-14" />
      </div>
    </div>
  )
}

/** Fastest first, in columns, each with a bar scaled to the slowest relay for quick comparison. */
export function RelayList({ relays }: { relays: Relay[] }) {
  const sorted = [...relays].sort((a, b) => (a.latency_ms ?? Infinity) - (b.latency_ms ?? Infinity))
  const slowest = Math.max(1, ...sorted.map((relay) => relay.latency_ms ?? 0))
  return (
    <ul className="grid gap-x-8 sm:grid-cols-2 lg:grid-cols-3">
      {sorted.map((relay) => (
        // The latency bar separates rows itself; no divider under it.
        <li key={relay.id} className="flex flex-col gap-2 py-3">
          <div className="flex items-baseline gap-2 text-sm">
            <span className="truncate">{relay.name}</span>
            {relay.self_hosted && <Hosting selfHosted className="text-xs" />}
            {relay.connected && <span className="text-xs text-muted-foreground">Connected</span>}
            <Latency value={relay.latency_ms} className="ml-auto" />
          </div>
          <div className="h-0.5 overflow-hidden rounded-full bg-foreground/8">
            {relay.latency_ms !== undefined && (
              <div
                className="h-full rounded-full bg-foreground/40"
                style={{ width: `${(relay.latency_ms / slowest) * 100}%` }}
              />
            )}
          </div>
        </li>
      ))}
    </ul>
  )
}

/** A row of the relay list (same markup, so the same height). */
function RelaySkeleton() {
  return (
    <div className="flex flex-col gap-2 py-3">
      <div className="flex items-baseline justify-between text-sm">
        <TextSkeleton className="w-20" />
        <TextSkeleton line="font-mono text-code" className="w-12" />
      </div>
      <div className="h-0.5 rounded-full bg-foreground/8" />
    </div>
  )
}

function Latency({ value, className }: { value?: number; className?: string }) {
  return (
    <span
      className={cn("font-mono text-code text-muted-foreground", value !== undefined && "text-foreground", className)}
    >
      {value !== undefined ? `${value} ms` : <span className="font-sans text-sm">Not measured yet</span>}
    </span>
  )
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading title={title} />
      {children}
    </section>
  )
}

/**
 * Reads like the other details ("On"); those who manage the machine change it from the same
 * caret menu the address uses. Until the machine confirms a change, a muted note says so.
 */
/** Whether `waiting` for this version has lasted longer than an answer takes. */
function useWaited(waiting: boolean, version: number) {
  const [over, setOver] = useState<number>()
  useEffect(() => {
    if (!waiting) return
    const timer = setTimeout(() => setOver(version), answersWithin)
    return () => {
      clearTimeout(timer)
      setOver(undefined)
    }
  }, [waiting, version])
  return waiting && over === version
}

function KeepAwake({ machine }: { machine: Machine }) {
  const keepAwake = useKeepAwake(machine)
  const availability = machine.availability!
  const waited = useWaited(availability.status === "pending" && machine.online, availability.desired_version)
  const on = availability.desired_mode === "keep_awake"
  const note = keepAwakeNote(availability.status, machine.alias, waited)
  const value = on ? "On" : "Off"
  return (
    <span className="flex min-w-0 items-center gap-2">
      {machine.can_maintain && availability.status !== "unsupported" ? (
        <DropdownMenu>
          <DropdownMenuTrigger
            disabled={keepAwake.isPending}
            className="inline-flex shrink-0 items-center gap-1 rounded-sm whitespace-nowrap outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
          >
            {value}
            <CaretDownIcon className="size-3.5 text-muted-foreground" />
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start" className="w-56">
            <DropdownMenuRadioGroup value={on ? "on" : "off"} onValueChange={(next) => keepAwake.set(next === "on")}>
              <DropdownMenuRadioItem value="on">On, stays awake</DropdownMenuRadioItem>
              <DropdownMenuRadioItem value="off">Off, may sleep</DropdownMenuRadioItem>
            </DropdownMenuRadioGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      ) : (
        <span className="shrink-0">{value}</span>
      )}
      {note && (
        <span
          className={cn(
            "min-w-0 truncate text-muted-foreground",
            (availability.status === "error" || waited) && "text-destructive",
          )}
          title={note}
        >
          · {note}
        </span>
      )}
    </span>
  )
}
