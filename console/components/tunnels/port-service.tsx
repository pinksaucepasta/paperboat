"use client"

import { WarningIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { ApiError, useApiQuery, useWorkspace } from "@/lib/api"
import { billingQuery, formatCount } from "@/lib/billing"
import { useQuery } from "@tanstack/react-query"
import { ownRegionsQuery, tunnelAddress, type Tunnel, type TunnelRoute } from "@/lib/tunnels"
import { Choice } from "@/components/choice"
import { LinkLive } from "@/components/tunnels/link-live"
import { Button } from "@/components/ui/button"
import { Field, FieldLabel } from "@/components/ui/field"
import { useShellState } from "@/lib/use-shell-state"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"

/** What listens on the port: a web app, or a TCP or UDP service, or one that needs both on the same port. */
export type Service = "web" | "tcp" | "udp" | "both"

const serviceNames: Record<Service, string> = { web: "Web app", tcp: "TCP", udp: "UDP", both: "TCP + UDP" }
export const serviceName = (service: Service) => serviceNames[service]

/** The usual port of what each service is most often used for, as the example. */
export const examplePorts: Record<Service, string> = {
  web: "3000",
  tcp: "5432",
  udp: "51820",
  both: "25565",
}

/** TCP services that strangers scan the internet for, by their usual port. */
const scannedPorts: Record<number, string> = {
  22: "SSH", 23: "Telnet", 445: "File sharing", 1433: "SQL Server", 1521: "Oracle", 2375: "Docker", 3306: "MySQL", 3389: "Remote Desktop",
  5432: "PostgreSQL", 5900: "VNC", 6379: "Redis", 9200: "Elasticsearch", 11211: "Memcached", 27017: "MongoDB",
}

/** What a port most likely needs: both, but for a well-known service that speaks TCP alone. */
export const likelyProtocol = (port: number): Service => (scannedPorts[port] ? "tcp" : "both")

/** How many public TCP or UDP tunnels the workspace's plan allows when all are in use; undefined while one is left, or not known. */
export function useFullPlan(service: Service) {
  const limits = useApiQuery(billingQuery(useWorkspace())).data?.limits
  if (service === "web" || !limits) return
  return (service === "both" ? (["tcp", "udp"] as const) : [service])
    .map((each) => limits[`public_${each}`])
    .find(({ used, limit }) => limit !== null && used >= limit)?.limit ?? undefined
}

/**
 * Whether a browser opens it, with one line under it: an example, or what to know before it gets a public address (the
 * plan has no room for it, or it is a service strangers look for). One line in every case, so nothing below it moves.
 */
export function ServiceChoice({
  value,
  onChange,
  port,
  open,
  privately,
}: {
  value: Service
  onChange: (web: boolean) => void
  /** The local port, once typed. */
  port?: number
  /** Whether anyone can reach a TCP or UDP service, which is what plans count. */
  open: boolean
  /** What the plan has no room for can be done without a tunnel, said in a few words. */
  privately?: string
}) {
  const full = useFullPlan(value)
  const scanned = value !== "udp" && port ? scannedPorts[port] : undefined
  return (
    <div className="flex flex-col gap-1.5">
      <ToggleGroup
        aria-label="What to share"
        value={[value === "web" ? "web" : "port"]}
        onValueChange={(next) => next[0] && onChange(next[0] === "web")}
        variant="segmented"
      >
        <ToggleGroupItem value="web">Web app</ToggleGroupItem>
        <ToggleGroupItem value="port">TCP / UDP</ToggleGroupItem>
      </ToggleGroup>
      <p role="status" className="flex items-center gap-1.5 text-xs text-muted-foreground">
        {open && full !== undefined ? (
          <span className="text-foreground">
            {full === 0
              ? "Needs Pro or your own edge. "
              : `All ${formatCount(full)} public TCP/UDP tunnels are in use. `}
            {privately}
          </span>
        ) : open && scanned ? (
          <>
            <WarningIcon aria-hidden weight="fill" className="size-3.5 shrink-0 text-warning" />
            <span className="text-foreground">
              {scanned} on {port} will be open to everyone.
            </span>
          </>
        ) : (
          value === "web" ? "A website, an API, a webhook." : "A game server, a database, SSH."
        )}
      </p>
    </div>
  )
}

/** The ways to a public TCP or UDP address past the plan, instead of a button that cannot be pressed. */
export function MorePorts({ children }: { children?: React.ReactNode }) {
  return (
    <>
      <div className="flex gap-2 *:flex-1 sm:contents">
        <Button variant="secondary" size="lg" nativeButton={false} render={<Link href="/network/regions" />}>
          Add an edge
        </Button>
        <Button variant={children ? "secondary" : "default"} size="lg" nativeButton={false} render={<Link href="/billing" />}>
          Upgrade
        </Button>
      </div>
      {children}
    </>
  )
}

/** Which of the two a TCP or UDP service speaks, beside its port. */
export function ProtocolChoice({
  value,
  onChange,
  tcpOnly,
}: {
  value: Service
  onChange: (value: Service) => void
  /** Only its owner opens it, which UDP cannot do. */
  tcpOnly?: boolean
}) {
  const options = (["both", "tcp", "udp"] as const).map((each) => ({
    value: each,
    label: each === "both" ? "Both" : serviceNames[each],
    ...(tcpOnly && each !== "tcp" && { disabled: true, detail: "Open to anyone." }),
  }))
  return (
    <Field className="gap-1.5">
      <FieldLabel>Protocol</FieldLabel>
      <Choice field name="protocol" title="Protocol" value={value} options={options} onChange={(next) => onChange(next as Service)} />
    </Field>
  )
}

/**
 * Where a public TCP or UDP address enters. Paperboat chooses among its own edges, so it is asked only of a workspace with
 * several regions of its own: `ownEdges` keeps every other one from asking the server.
 */
export function useRegion(name: string, ownEdges: boolean) {
  const workspace = useWorkspace()?.id ?? ""
  const regions = useQuery({ ...ownRegionsQuery(workspace), enabled: ownEdges && Boolean(workspace) }).data ?? []
  const [chosen, choose] = useShellState<string | undefined>(`tunnels/port-service.tsx:region:${name}`, undefined)
  const several = ownEdges && regions.length > 1
  return { regions: several ? regions : [], chosen: several ? chosen : undefined, choose }
}

export function RegionChoice({ region }: { region: ReturnType<typeof useRegion> }) {
  const { regions, chosen, choose } = region
  if (!regions.length) return null
  return (
    <Field className="min-w-0 gap-1.5">
      <FieldLabel>Region</FieldLabel>
      <Choice
        field
        name="region"
        title="Region"
        value={chosen ?? regions.find((each) => each.primary)?.id ?? ""}
        options={regions.map(({ id, name, online, primary }) => ({
          value: id,
          label: name,
          online,
          disabled: !online,
          detail: online ? (primary ? "Primary" : undefined) : "Offline",
        }))}
        onChange={choose}
      />
    </Field>
  )
}

/**
 * The server asks once before it shares a UDP service that is often abused to flood other people; its message is the
 * warning, and sending the same service again with `acknowledge_abuse_risk` is the yes.
 */
export const needsConfirmation = (error: unknown): error is ApiError =>
  error instanceof ApiError && error.code === "confirm_abused_service"

/** The public port of a TCP or UDP route; web and TLS passthrough share 443. */
export const publicPort = (route: TunnelRoute) =>
  route.public_udp_port ?? (route.protocol === "tcp" ? route.public_tcp_port : undefined)

/** A new TCP or UDP tunnel's address: a host name and port, or the pb command that opens a private one. */
export function PortLive({ tunnel, waiting, note, onDone }: { tunnel: Tunnel; waiting?: string; note?: React.ReactNode; onDone: () => void }) {
  return (
    <LinkLive
      title={note ? `${tunnel.name} is created` : `${tunnel.name} is live`}
      endpoint={tunnelAddress(tunnel)}
      who={
        tunnel.access_mode === "public"
          ? "Anyone with the address can connect."
          : "Only you can connect: run this on one of your machines."
      }
      note={note}
      waiting={waiting}
      onDone={onDone}
    />
  )
}
