"use client"

import { CaretDownIcon, HardDrivesIcon } from "@phosphor-icons/react"
import {
  machineOwner,
  edgesQuery,
  machineLatencyQuery,
  meQuery,
  useApiQuery,
  workspacesQuery,
  type Machine,
} from "@/lib/api"
import { formatPlatform } from "@/lib/format"
import { MachineAddressDetail } from "@/components/machine-address"
import { Time } from "@/components/time"
import { useLastCount } from "@/lib/last-count"
import { cn } from "@/lib/utils"
import { CopyRow } from "@/components/copy-button"
import { DangerZone } from "@/components/machine-identity"
import { FrontDesk, FrontDeskTip } from "@/components/front-desk"
import { InfoTip } from "@/components/info-tip"
import { useCurrentMachine, useMachineLoading } from "@/components/machine-shell"
import { StatusDot, machineVersion } from "@/components/machine-status"
import { MachineUpdate, UpdateAttention, updateNeedsAttention } from "@/components/machine-update"
import { useKeepAwake } from "@/components/machine-actions"
import { Skeleton } from "@/components/ui/skeleton"
import { DangerZone as DangerZonePanel, SectionHeading } from "@/components/section"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"

export function MachineOverview() {
  const machine = useCurrentMachine()
  const { data: me } = useApiQuery(meQuery)
  const owner = machineOwner(machine, me)
  const teams = useApiQuery(workspacesQuery)
  if (useMachineLoading()) return <OverviewSkeleton />

  return (
    <div className="flex flex-col gap-10">
      <UpdateAttention machine={machine} />
      <Section title="Details">
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          <Detail label="Name">{machine.alias}</Detail>
          <Detail label="Owner">
            {owner === "you"
              ? "You"
              : owner === "team"
                ? (teams.data?.find((team) => team.id === machine.owner_team_id)?.name ?? "Your team")
                : owner === "shared"
                  ? "Shared with you"
                  : undefined}
          </Detail>
          <Detail label="Address" control>
            <MachineAddressDetail machine={machine} />
          </Detail>
          <Detail label="IP" copy={machine.assigned_ip} mono>
            {machine.assigned_ip}
          </Detail>
          <Detail label="OS">
            {formatPlatform(machine.platform)} {machine.architecture}
          </Detail>
          <Detail label="Version">
            <span className="inline-flex items-center gap-1.5">
              <span className="font-mono text-code">{machineVersion(machine) ?? "—"}</span>
              <MachineUpdate machine={machine} />
              <UpdateHealth machine={machine} />
            </span>
          </Detail>
          <Detail label="Keep awake">{machine.availability && <KeepAwake machine={machine} />}</Detail>
          <Detail label="Front desk" tip={<FrontDeskTip />} control>
            <FrontDesk />
          </Detail>
          <Detail label="Added">{machine.enrolled_at && <Time iso={machine.enrolled_at} />}</Detail>
          <Detail label="Last seen">
            {machine.online ? "Connected" : machine.last_seen_at && <Time iso={machine.last_seen_at} relative />}
          </Detail>
          <Detail label="Machine ID" mono copy={machine.id}>
            {machine.id}
          </Detail>
          <Detail label="Identity key" mono copy={machine.public_identity_key}>
            {machine.public_identity_key}
          </Detail>
        </dl>
      </Section>
      <Network />
      <DangerZone machine={machine} />
    </div>
  )
}

/** The loaded Overview's grid, edge cards and danger zone, with placeholders for the values. */
function OverviewSkeleton() {
  return (
    <div className="flex flex-col gap-10">
      <Section title="Details">
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          {detailLabels.map((label) => (
            <Detail key={label} label={label}>
              <Skeleton className="h-4 w-32 max-w-full" />
            </Detail>
          ))}
        </dl>
      </Section>
      <Network />
      {/* Shown to those who manage the machine, the usual case; Remove works once it loads. */}
      <DangerZonePanel
        title="Remove machine"
        description="It loses access right away and its open sessions end."
        action="Remove"
        onAction={() => {}}
      />
    </div>
  )
}

const detailLabels = [
  "Name",
  "Owner",
  "Address",
  "IP",
  "OS",
  "Version",
  "Keep awake",
  "Front desk",
  "Added",
  "Last seen",
  "Machine ID",
  "Identity key",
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
    <span className="text-muted-foreground">
      · {rollbacks === 1 ? "last update rolled back" : `${rollbacks} updates rolled back`}
    </span>
  )
}

/** What the machine measured to the edges and relays it can use; empty until it has reported. */
type Relay = { id: string; name: string; self_hosted?: boolean; latency_ms?: number }

/**
 * Where this machine's traffic goes: Paperboat's edge regions (previews and tunnels), your own,
 * and the relay regions used when a direct path is not possible. Times are the machine's best
 * connect time to each region, reported every few minutes, and show a dash until it has reported.
 */
function Network() {
  const machine = useCurrentMachine()
  const { data: edges, isError } = useApiQuery(edgesQuery)
  const loading = useMachineLoading()
  // The loading stand-in's id is not a machine: asking for its latency answers 404.
  const { data: measured, isPending: measuring } = useApiQuery({ ...machineLatencyQuery(machine.id), enabled: !loading })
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
  // every region is listed; while it is being asked, placeholders, so tiles do not appear and go.
  const isPending = !isError && (!edges || measuring)
  const used = tiles.filter((tile) => edgeLatency.get(tile.id)?.placement)
  const rtt = (id: string) => edgeLatency.get(id)?.rtt_ms ?? Infinity
  const shown = (used.length ? used : tiles).toSorted((a, b) => rtt(a.id) - rtt(b.id))
  const relays: Relay[] = (measured ?? [])
    .filter((item) => item.role === "relay")
    .map((item) => ({ id: item.region, name: item.name, self_hosted: item.self_hosted, latency_ms: item.rtt_ms }))
  // As many placeholders as this machine had regions the last time, so what is below stays where it is.
  const lastTiles = useLastCount(`edges:${machine.id}`, isPending || isError ? undefined : shown.length) || 2
  const lastRelays = useLastCount(`relays:${machine.id}`, measured && relays.length) || 1
  const tilesLoading = Array.from({ length: lastTiles }, (_, index) => <EdgeTileSkeleton key={index} />)

  return (
    <Section title="Network">
      <div className="flex flex-col gap-6">
        <div className="flex flex-col gap-2">
          <h3 className="flex items-center gap-1.5 text-xs text-muted-foreground">
            Edge regions
            <InfoTip label="About edge regions">
              Terminals in the browser, previews and tunnels come through these. {used.length > 1 && "The machine stays connected to both."}
            </InfoTip>
          </h3>
          {!isPending && shown.length === 0 && (
            <InPlaceOf placeholder={<div className="grid gap-3 sm:grid-cols-2">{tilesLoading}</div>}>
              {isError ? "Couldn’t load regions" : "No regions available"}
            </InPlaceOf>
          )}
          <div className="grid gap-3 empty:hidden sm:grid-cols-2">
            {isPending ? tilesLoading : shown.map((tile) => (
              <EdgeTile
                key={`${edgeLatency.get(tile.id)?.self_hosted ? "own" : "managed"}:${tile.id}`}
                name={tile.name}
                status={tile.status}
                latency={edgeLatency.get(tile.id)?.rtt_ms}
                selfHosted={edgeLatency.get(tile.id)?.self_hosted}
              />
            ))}
          </div>
        </div>
        <div className="flex flex-col gap-2">
          <h3 className="flex items-center gap-1.5 text-xs text-muted-foreground">
            Relay regions
            <InfoTip label="About relay regions">Used when your machines can’t reach this machine directly.</InfoTip>
          </h3>
          {relays.length > 0 ? (
            <RelayList relays={relays} />
          ) : measuring ? (
            <RelayListSkeleton rows={lastRelays} />
          ) : (
            <InPlaceOf placeholder={<RelayListSkeleton rows={lastRelays} />}>
              No relay times from {machine.alias} in the last hour.
            </InPlaceOf>
          )}
        </div>
      </div>
    </Section>
  )
}

/** A line said instead of a list, as high as the list's placeholders were: the page does not move when it turns out empty. */
function InPlaceOf({ placeholder, children }: { placeholder: React.ReactNode; children: React.ReactNode }) {
  return (
    <div className="grid *:col-start-1 *:row-start-1">
      <div aria-hidden className="invisible">
        {placeholder}
      </div>
      <p className="text-sm text-muted-foreground">{children}</p>
    </div>
  )
}

function Hosting({ selfHosted, className }: { selfHosted?: boolean; className?: string }) {
  return selfHosted ? (
    // Baseline-aligned like plain text: the icon centers itself and stays out of baseline
    // alignment, so the label's baseline is the text's (an icon's baseline is its bottom edge).
    <span className={cn("inline-flex items-baseline gap-1 text-muted-foreground", className)}>
      <HardDrivesIcon className="size-3.5 self-center" />
      <span>Self-hosted</span>
    </span>
  ) : (
    <span className={cn("text-muted-foreground", className)}>Paperboat</span>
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
        <span className="font-medium trim-cap">{name}</span>
        {status && <StatusDot online={ready} />}
        {status && !ready && (
          <span className="text-xs text-muted-foreground trim-cap">
            {status === "draining" ? "Being replaced" : "Not reachable"}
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
      <div className="flex items-center justify-between text-sm">
        <Skeleton className="h-4 w-20" />
        <Skeleton className="my-1.5 h-4 w-28" />
      </div>
    </div>
  )
}

/** Fastest first, in columns, each with a bar scaled to the slowest relay for quick comparison. */
function RelayList({ relays }: { relays: Relay[] }) {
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

/** Rows of the relay list (same markup, so the same height). */
function RelayListSkeleton({ rows }: { rows: number }) {
  return (
    <div className="grid gap-x-8 sm:grid-cols-2 lg:grid-cols-3">
      {Array.from({ length: rows }, (_, index) => (
        <div key={index} className="flex flex-col gap-2 py-3">
          <div className="flex h-[1lh] items-center justify-between text-sm">
            <Skeleton className="h-4 w-20" />
            <Skeleton className="h-4 w-12" />
          </div>
          <div className="h-0.5 rounded-full bg-foreground/8" />
        </div>
      ))}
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
function KeepAwake({ machine }: { machine: Machine }) {
  const keepAwake = useKeepAwake(machine)
  const availability = machine.availability!
  const on = availability.desired_mode === "keep_awake"
  const note =
    availability.status === "unsupported"
      ? "Not supported on this machine"
      : availability.status === "error"
        ? "Couldn’t apply"
        : availability.status === "pending"
          ? `Waiting for ${machine.alias}`
          : undefined
  const value = on ? "On" : "Off"
  return (
    <span className="flex items-center gap-2">
      {machine.can_manage && availability.status !== "unsupported" ? (
        <DropdownMenu>
          <DropdownMenuTrigger
            disabled={keepAwake.isPending}
            className="inline-flex items-center gap-1 rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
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
        <span>{value}</span>
      )}
      {note && (
        <span className={cn("text-muted-foreground", availability.status === "error" && "text-destructive")}>
          · {note}
        </span>
      )}
    </span>
  )
}

export function Detail({
  label,
  mono,
  copy,
  control,
  tip,
  children,
}: {
  label: string
  /** An ⓘ after the label. */
  tip?: React.ReactNode
  mono?: boolean
  copy?: string
  /** The value is its own full-width control (like the copy rows), so it is not clipped. */
  control?: boolean
  children: React.ReactNode
}) {
  const value = children || <span className="text-muted-foreground">—</span>
  return (
    <div className="flex min-h-11 min-w-0 items-center gap-4 border-b border-divider py-1 text-sm">
      <dt className="flex w-28 shrink-0 items-center gap-1.5 text-muted-foreground">
        {label}
        {tip}
      </dt>
      <dd className={cn("min-w-0 flex-1", mono && "font-mono text-code")}>
        {copy ? (
          <CopyRow value={copy} className="-ml-2.5">
            {value}
          </CopyRow>
        ) : control ? (
          value
        ) : (
          <div className="truncate max-sm:whitespace-normal">{value}</div>
        )}
      </dd>
    </div>
  )
}
