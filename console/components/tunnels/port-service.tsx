"use client"

import { WarningIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { ApiError, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { billingQuery, formatCount } from "@/lib/billing"
import { useQuery } from "@tanstack/react-query"
import { ownRegionsQuery, tunnelAddress, type Tunnel, type TunnelRoute } from "@/lib/tunnels"
import { Choice } from "@/components/choice"
import { CopyRow } from "@/components/copy-button"
import { FixedField } from "@/components/crumb-picker"
import { LinkLive } from "@/components/tunnels/link-live"
import { MachineChoice, PortInput, type usePort } from "@/components/tunnels/machine-choice"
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
  privately,
}: {
  value: Service
  onChange: (web: boolean) => void
  /** The local port, once typed. */
  port?: number
  /** The plan has no public ports, and `PrivatePort` below says what works without them. */
  privately?: boolean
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
        {privately ? (
          "This works privately already. There is nothing to create."
        ) : full !== undefined ? (
          <span className="text-foreground">
            {full === 0 ? "Needs Pro or your own edge." : `All ${formatCount(full)} public TCP/UDP tunnels are in use.`}
          </span>
        ) : scanned ? (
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
export function MorePorts() {
  return (
    <>
      <Button variant="secondary" size="lg" nativeButton={false} render={<Link href="/network/regions" />}>
        Add an edge
      </Button>
      <Button size="lg" nativeButton={false} render={<Link href="/billing" />}>
        Upgrade
      </Button>
    </>
  )
}

/** The ports private access covers by itself (shared/policy DefaultPrivatePorts). */
const privatePort = (port: number) => port === 80 || port === 443 || port >= 1024

/**
 * What the Free plan has in place of a public port: the address each machine has for its owner's other computers, on which
 * every TCP and UDP port answers already (cli/internal/machineloopback). There is no tunnel, so nothing is asked or made.
 */
export function PrivatePort({
  machine,
  setMachine,
  mine,
  port,
}: {
  machine?: Machine
  setMachine: (machine: Machine) => void
  mine: (machine: Machine) => boolean
  port: ReturnType<typeof usePort>
}) {
  const usable = (each: Machine) => each.online && mine(each) && Boolean(each.assigned_ip)
  const ip = machine && usable(machine) && port.value && privatePort(port.value) ? machine.assigned_ip : undefined
  const link = "text-foreground underline underline-offset-4"
  return (
    <>
      <div className="grid grid-cols-[minmax(0,1fr)_6rem] gap-3">
        <Field className="min-w-0 gap-1.5">
          <FieldLabel>Machine</FieldLabel>
          <MachineChoice
            value={machine}
            onChange={setMachine}
            usable={usable}
            why={(each) => (each.online && !mine(each) ? "Not yours" : undefined)}
          />
        </Field>
        <Field className="gap-1.5">
          <FieldLabel htmlFor="tunnel-port">Port</FieldLabel>
          <PortInput port={port} placeholder={examplePorts.both} />
        </Field>
      </div>
      {ip ? (
        <div className="grid gap-3 sm:grid-cols-2">
          <PrivateAddress label="On your computers" value={`${ip}:${port.value}`} note="With pb, TCP or UDP." />
          {/* The app's VPN shows a machine's 127.100.x.y as 100.127.x.y (cli/mobile/machines.go, deviceAddress). */}
          <PrivateAddress
            label="On your phone"
            value={`${ip.replace(/^127\.100\./, "100.127.")}:${port.value}`}
            note="With the app’s VPN on."
          />
        </div>
      ) : (
        <Field className="min-w-0 gap-1.5">
          <FieldLabel>Address</FieldLabel>
          <FixedField>
            {machine && !usable(machine)
              ? `${machine.alias} is ${machine.online ? "not reachable privately" : "offline"}`
              : port.value
                ? "Private access starts at port 1024"
                : port.text
                  ? "Use a port from 1 to 65535"
                  : "Type the port"}
          </FixedField>
          <p className="text-xs text-muted-foreground">For your computers with pb, and your phone.</p>
        </Field>
      )}
      <p className="border-t border-divider pt-4 text-sm text-muted-foreground">
        To open it to anyone, get{" "}
        <Link href="/billing" className={link}>
          Pro
        </Link>{" "}
        or{" "}
        <Link href="/network/regions" className={link}>
          your own edge
        </Link>
        .
      </p>
    </>
  )
}

const PrivateAddress = ({ label, value, note }: { label: string; value: string; note: string }) => (
  <Field className="min-w-0 gap-1.5">
    <FieldLabel>{label}</FieldLabel>
    <CopyRow
      value={value}
      className="h-7 border border-input bg-input/20 px-2 py-0 font-mono text-sm md:text-xs/relaxed dark:bg-input/30"
    />
    <p className="text-xs text-muted-foreground">{note}</p>
  </Field>
)

/** Which of the two a TCP or UDP service speaks, beside its port. */
export function ProtocolChoice({ value, onChange }: { value: Service; onChange: (value: Service) => void }) {
  const options = (["both", "tcp", "udp"] as const).map((each) => ({
    value: each,
    label: each === "both" ? "Both" : serviceNames[each],
  }))
  return (
    <Field className="gap-1.5">
      <FieldLabel>Protocol</FieldLabel>
      <Choice field name="protocol" title="Protocol" value={value} options={options} onChange={(next) => onChange(next as Service)} />
    </Field>
  )
}

/**
 * Where a public TCP or UDP address enters, and the host name it gets there. Paperboat chooses among its own edges, so the
 * region is asked only of a workspace with several of its own. `on` keeps a web tunnel from asking the server.
 */
export function useRegion(name: string, on: boolean) {
  const workspace = useWorkspace()?.id ?? ""
  const { regions = [], default_hostname } = useQuery({ ...ownRegionsQuery(workspace), enabled: on && Boolean(workspace) }).data ?? {}
  const [chosen, choose] = useShellState<string | undefined>(`tunnels/port-service.tsx:region:${name}`, undefined)
  const several = on && regions.length > 1
  return {
    regions: several ? regions : [],
    chosen: several ? chosen : undefined,
    choose,
    hostname: (several && regions.find((each) => each.id === chosen)?.hostname) || (default_hostname ?? ""),
  }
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
