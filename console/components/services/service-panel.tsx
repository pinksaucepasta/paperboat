"use client"

import { ArrowSquareOutIcon, CaretLeftIcon, CircleNotchIcon, PlusIcon, PowerIcon, XIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useDeferredValue, useEffect, useState } from "react"
import { toast } from "sonner"
import { ApiError, clientConfigQuery, meQuery, useApiQuery, useMachine, useWorkspace, type Machine } from "@/lib/api"
import { useAddresses, useShownService } from "@/lib/machine-domains"
import { madeBy, peopleLine, policyQuery, serviceReachQuery } from "@/lib/policy"
import { allowRuleHref } from "@/lib/policy-rule"
import { connectLines, hasPort, portEntries, portsText, type ServicePorts } from "@/lib/service-commands"
import {
  addPortsProblem,
  addSubnetHost,
  allServicesQuery,
  browserUrl,
  canonicalPorts,
  changePorts,
  changeTarget,
  checkDevicePorts,
  confirmNetwork,
  firstInRange,
  hostName,
  policyTarget,
  readableName,
  runsOn,
  subnetHostPageSize,
  subnetHostsQuery,
  targetProblem,
  wakeService,
  type Service,
  type SubnetHost,
} from "@/lib/services"
import { cursorPageSize } from "@/lib/cursor-pages"
import { sshName } from "@/lib/ssh-names"
import { addressTips, computerTitle, phoneAddress, phoneTitle } from "@/lib/machine-addresses"
import { isWebAddress, publicationsQuery, tunnelAddress } from "@/lib/tunnels"
import { useNow } from "@/lib/use-now"
import { useTimeFormat } from "@/lib/use-time-format"
import { cn } from "@/lib/utils"
import { CommandBlock } from "@/components/command-block"
import { CopyButton, CopyRow, CopyText } from "@/components/copy-button"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { EditPencil, InPlaceButtons, inPlaceInput } from "@/components/in-place"
import { ListPager } from "@/components/list-pager"
import { SearchField } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { StatusDot, WithDot } from "@/components/status-dot"
import { Time } from "@/components/time"
import { PanelSection } from "@/components/panel-section"
import type { PublishDraft } from "@/components/services/publish-dialog"
import { serviceType, typeLabels } from "@/components/services/service-types"
import { ListSkeleton } from "@/components/skeletons"
import { Badge } from "@/components/ui/badge"
import { FieldError } from "@/components/ui/field"
import { Button } from "@/components/button"
import { Input } from "@/components/input"
import { canTunnel } from "@/components/tunnels/machine-choice"
import { isOver, TunnelDot, tunnelStatusCell, tunnelWords } from "@/components/tunnels/tunnel-status"
import { SheetHeader, SheetTitle } from "@/components/sheet"
import { TextButton } from "@/components/text-button"

/** Asks the publishing machine to wake a host (Wake-on-LAN). `told`: say so in a toast, where no panel shows what follows. */
export function useWake(service: Service, told = false) {
  const ws = useWorkspace()?.id ?? ""
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: () => wakeService(ws, service.id),
    onSuccess: async () => {
      if (told)
        toast.success(`${service.machine_alias} is waking ${service.name}`, {
          description: "It can take a minute to start.",
        })
      await queryClient.invalidateQueries({ queryKey: ["services"] })
    },
    onError: (error) => errorToast(`Couldn’t wake ${service.name}`, error),
  })
}

/** A device somebody opens has its ports checked. */
function usePortCheck(service: Service, ip: string | undefined, device: boolean) {
  const ws = useWorkspace()?.id ?? ""
  const allowed = device && (service.reachable_by_you || service.can_manage)
  useEffect(() => {
    if (!allowed) return
    // The panel shows what is known either way; only a full queue is worth saying.
    checkDevicePorts(ws, service.id, ip).catch((error: unknown) => {
      if (error instanceof ApiError && error.code === "check_queue_full") errorToast("Ports weren’t checked", error)
    })
  }, [ws, service.id, ip, allowed])
}

/** One service, opened from its row. A subnet lists its hosts, and each opens here in turn. */
export function ServicePanel({
  service: listed,
  onPublish,
  onTunnel,
  back,
}: {
  service: Service
  onPublish: (draft: PublishDraft) => void
  /** Opens New tunnel for the service. */
  onTunnel: (service: Service) => void
  /** The network this device was opened from. */
  back?: { name: string; go: () => void }
}) {
  const service = useShownService(listed)
  const [, ...others] = useAddresses(listed.fqdn)
  const machine = useMachine(service.machine_id).data
  const [host, setHost] = useState<SubnetHost | null>(null)
  // A network's device that is a service of its own opens as that service.
  const ws = useWorkspace()?.id ?? ""
  const [published, setPublished] = useState("")
  const siblings = useApiQuery({
    ...allServicesQuery(ws, listed.machine_id, ""),
    enabled: Boolean(published) || (service.kind === "host" && Boolean(service.app_count)),
  })
  const opened = siblings.data?.items.find((item) => item.id === published)
  usePortCheck(service, undefined, service.kind === "host")
  const alias = service.machine_alias
  const offline = machine?.online === false
  // Said first when nothing below would work yet.
  const denied = service.scope !== "all_machines" && !service.reachable_by_you
  if (opened)
    return (
      <ServicePanel
        key={opened.id}
        service={opened}
        onPublish={onPublish}
        onTunnel={onTunnel}
        back={{ name: service.name, go: () => setPublished("") }}
      />
    )
  const tunnels = !denied && machine && (
    <Tunnels service={service} machine={machine} onCreate={() => onTunnel(service)} />
  )
  const up = host ? { name: service.name, go: () => setHost(null) } : back
  return (
    <>
      <SheetHeader className="gap-1 border-b border-divider p-6 pr-14">
        {up && (
          <TextButton
            onClick={up.go}
            className="-ml-1 flex w-fit items-center gap-1 rounded-sm text-xs text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
          >
            <CaretLeftIcon className="size-3.5" />
            {up.name}
          </TextButton>
        )}
        <SheetTitle className="text-base">{host ? host.name || host.ip : service.name}</SheetTitle>
        {!host && service.kind === "host" && service.can_manage ? (
          <TargetLine key={service.id} service={service} />
        ) : (
          <p className="text-sm text-muted-foreground">
            {host
              ? `Device · ${host.ip} near ${alias}`
              : `${typeLabels[serviceType(service.kind)]} · ${describe(service)}`}
          </p>
        )}
        {!offline && service.elsewhere && <Elsewhere service={service} />}
        {!host && !offline && service.last_seen && (
          <p className="mt-1 text-sm text-muted-foreground">
            Last seen <Time iso={service.last_seen} relative />
          </p>
        )}
        {offline && (
          <p className="mt-1 text-sm">
            <WithDot before dot={<StatusDot online={false} />}>
              <span>
                {service.kind === "host" && !host
                  ? `${alias} is offline, so ${service.name} can’t be reached or woken.`
                  : `${alias} is offline. This answers once it is back.`}
              </span>
            </WithDot>
          </p>
        )}
      </SheetHeader>
      <div className="flex flex-col gap-8 overflow-y-auto p-6 text-sm">
        {denied && !host && <Access service={service} denied />}
        {host ? (
          <SubnetHostDetail
            service={service}
            host={host}
            onPublish={
              service.can_manage
                ? () =>
                    onPublish({
                      machineId: service.machine_id,
                      kind: "host",
                      target: host.ip,
                      hints: host.name ? [host.name] : [],
                    })
                : undefined
            }
          />
        ) : service.kind === "subnet" ? (
          <SubnetHosts
            service={service}
            onOpen={(device) => (device.service_id ? setPublished(device.service_id) : setHost(device))}
          />
        ) : service.kind === "host" ? (
          <>
            <Address address={service.address} url={browserUrl(service)} others={others} />
            <Connect
              address={service.address}
              ports={service.ports}
              checking={service.ports_checking}
              machine={alias}
            />
            {tunnels}
            <Ports service={service} />
            <Wake service={service} offline={offline} />
            <DeviceApps
              service={service}
              siblings={siblings}
              onOpen={setPublished}
              onNewApp={
                service.can_manage
                  ? () => onPublish({ machineId: service.machine_id, kind: "port", place: { on: service.id } })
                  : undefined
              }
            />
          </>
        ) : service.kind === "host_port" ? (
          <>
            <Address url={browserUrl(service)} others={others} />
            {tunnels}
          </>
        ) : (
          <>
            <Address
              address={machine?.assigned_ip && `${machine.assigned_ip}:${service.port}`}
              url={browserUrl(service)}
              others={others}
              pattern={service.scope === "all_machines" ? `https://${readableName(service.fqdn)}` : undefined}
            />
            {machine?.assigned_ip && (
              <Connect
                address={machine.assigned_ip}
                ports={service.port ? [service.port] : []}
                checking={false}
                known
              />
            )}
            {tunnels}
          </>
        )}
        {!host && !denied && <Access service={service} />}
      </div>
    </>
  )
}

/** Every tunnel that forwards to an app or device, running or paused, and the way to make another one. */
function Tunnels({ service, machine, onCreate }: { service: Service; machine: Machine; onCreate: () => void }) {
  const ws = useWorkspace()?.id ?? ""
  const [page, go] = useState(1)
  const query = useApiQuery({
    ...publicationsQuery({ workspace: ws, q: "", page, state: "", service: service.id }),
    enabled: Boolean(ws),
  })
  const now = useNow(30_000)
  const items = query.data?.items ?? []
  const create = canTunnel(machine)
  if (!items.length && !query.isError && !create) return null
  return (
    <PanelSection
      title="Tunnels"
      action={
        create && (
          <Button variant="outline" size="lg" onClick={onCreate}>
            <PlusIcon data-icon="inline-start" />
            New tunnel
          </Button>
        )
      }
    >
      {query.isError && !query.data && <LoadError what="tunnels" error={query.error} retry={() => query.refetch()} />}
      {items.length > 0 && (
        <ul className="flex flex-col divide-y divide-divider border-y border-divider">
          {items.map((tunnel) => {
            const address = tunnelAddress(tunnel)
            const over = isOver(tunnel, now)
            const problem = tunnelWords(tunnel, over)
            return (
              <li key={tunnel.id} className="flex items-center gap-1 py-2">
                <div className="flex min-w-0 flex-1 flex-col items-start">
                  <span className="flex max-w-full items-center gap-2">
                    <WithDot capitals dot={<TunnelDot tunnel={tunnel} over={over} />}>
                      <Link
                        href={`/tunnels/${encodeURIComponent(tunnel.id)}`}
                        title={tunnel.name}
                        className="truncate rounded-sm font-medium outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/30"
                      >
                        {tunnel.name}
                      </Link>
                    </WithDot>
                    {!problem && (
                      <span className="shrink-0 text-xs text-muted-foreground">{tunnelStatusCell(tunnel, now)}</span>
                    )}
                  </span>
                  {address && (
                    <span className="max-w-full truncate font-mono text-xs text-muted-foreground" title={address}>
                      {address}
                    </span>
                  )}
                  {problem && <span className="text-xs text-muted-foreground">{problem}</span>}
                </div>
                {address && <CopyButton value={address} label={`Copy ${address}`} />}
                {isWebAddress(address) && <OpenLink href={address} />}
              </li>
            )
          })}
        </ul>
      )}
      {query.data && <ListPager page={page} size={cursorPageSize} total={query.data.total} go={go} />}
    </PanelSection>
  )
}

function describe(service: Service): string {
  if (service.scope === "all_machines") return `Port ${service.port} on every machine`
  if (service.kind === "port") return `Port ${service.port} on ${service.machine_alias}`
  if (service.kind === "host_port") return `Port ${service.port} on ${runsOn(service)} near ${service.machine_alias}`
  return `${service.target} near ${service.machine_alias}`
}

/** Its machine is in another network. Behind a replaced router it is still this one: whoever manages it says so. */
function Elsewhere({ service }: { service: Service }) {
  const ws = useWorkspace()?.id ?? ""
  const queryClient = useQueryClient()
  const confirm = useMutation({
    mutationFn: () => confirmNetwork(ws, service.id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["services"] }),
  })
  return (
    <div className="mt-1 flex flex-col items-start gap-1 text-sm">
      <p>{service.machine_alias} is in another network now. This works again once it is back.</p>
      {service.can_manage && service.kind !== "host_port" && (
        <p className="text-muted-foreground">
          Replaced the router?{" "}
          <TextButton
            onClick={() => confirm.mutate()}
            disabled={confirm.isPending}
            className="text-foreground underline underline-offset-4"
          >
            This is its network
          </TextButton>
        </p>
      )}
      {confirm.error && (
        <p className="text-xs text-destructive">
          <ErrorMessage error={confirm.error} />
        </p>
      )}
    </div>
  )
}

/** A device's IP line. Whoever manages it changes the address there: Enter saves, Escape cancels. */
function TargetLine({ service }: { service: Service }) {
  // undefined: not edited yet; false: an edit just closed.
  const [editing, setEditing] = useState<boolean>()
  if (editing) return <TargetEditor service={service} onDone={() => setEditing(false)} />
  return (
    <div className="group/title flex min-w-0 items-center gap-1">
      <p className="text-sm text-muted-foreground">
        {typeLabels[serviceType(service.kind)]} · {describe(service)}
      </p>
      <EditPencil label="Edit IP address" returned={editing === false} onClick={() => setEditing(true)} />
    </div>
  )
}

function TargetEditor({ service, onDone }: { service: Service; onDone: () => void }) {
  const ws = useWorkspace()?.id ?? ""
  const queryClient = useQueryClient()
  const current = service.target ?? ""
  const [target, setTarget] = useState(current)
  const next = target.trim()
  const wrong = next ? targetProblem("host", next) : "Enter an IP address or a DNS name."
  const save = useMutation({
    mutationFn: () => changeTarget(ws, service.id, next),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ["services"] })
      onDone()
    },
  })
  return (
    <form
      className="flex min-w-0 flex-col gap-1 text-sm"
      onSubmit={(event) => {
        event.preventDefault()
        if (next === current) onDone()
        else if (!wrong && !save.isPending) save.mutate()
      }}
      onKeyDown={(event) => {
        if (event.key !== "Escape") return
        event.stopPropagation() // the panel stays open
        if (!save.isPending) onDone()
      }}
    >
      <div className="flex min-w-0 items-center gap-1">
        <Input
          autoFocus
          aria-label="IP address"
          value={target}
          maxLength={253}
          onChange={(event) => setTarget(event.target.value)}
          aria-invalid={Boolean(wrong)}
          size={Math.max(target.length, 15)}
          className={`${inPlaceInput} font-mono text-code`}
          autoComplete="off"
          spellCheck={false}
        />
        <InPlaceButtons pending={save.isPending} invalid={Boolean(wrong)} onCancel={onDone} />
      </div>
      {(wrong || save.isError) && (
        <p className="text-xs text-destructive">{wrong ?? <ErrorMessage error={save.error} />}</p>
      )}
    </form>
  )
}

/** The service by name, then its computer and app IPs. */
function Address({
  address,
  url,
  pattern,
  others = [],
}: {
  address?: string
  url?: string
  pattern?: string
  /** The same service's names under the domains that are not shown first. */
  others?: string[]
}) {
  const phone = phoneAddress(address)
  return (
    <PanelSection title="Address">
      <dl className="flex flex-col gap-4">
        {(url ?? pattern) && (
          <div className="flex flex-col gap-1">
            <dd className="flex items-center gap-1">
              <CopyRow value={url ?? pattern ?? ""} className="h-9 min-w-0 surface px-3.5 font-mono text-code" />
              {url && <OpenLink href={url} />}
            </dd>
            {others.map((other) => (
              <dd key={other} className="flex items-center gap-1">
                <CopyRow
                  value={`https://${readableName(other)}`}
                  className="h-9 min-w-0 surface px-3.5 font-mono text-code text-muted-foreground"
                />
                {url && <OpenLink href={`https://${other}`} />}
              </dd>
            ))}
            <dt className="sr-only">Address</dt>
          </div>
        )}
        {address && <Ip name="Computer IP" tip={addressTips.computer} value={address} />}
        {phone && <Ip name="App IP" tip={addressTips.phone} value={phone} />}
      </dl>
    </PanelSection>
  )
}

const Ip = ({ name, tip, value }: { name: string; tip: string; value: string }) => (
  <div className="flex flex-col gap-1">
    <dd>
      <CopyRow value={value} className="h-9 surface px-3.5 font-mono text-code" />
    </dd>
    <dt className="text-xs text-muted-foreground">
      {name}. {tip}
    </dt>
  </div>
)

const OpenLink = ({ href }: { href: string }) => (
  <Button
    variant="ghost"
    size="icon-lg"
    aria-label={`Open ${href}`}
    className="shrink-0 text-muted-foreground hover:text-foreground"
    render={<a href={href} target="_blank" rel="noopener" />}
    nativeButton={false}
  >
    <ArrowSquareOutIcon className="size-4" />
  </Button>
)

/** Ready-made commands for the ports the host has, each copied by its row; web ports also open. */
function Connect({
  address = "",
  ports,
  checking,
  machine,
  known,
  without,
}: {
  address?: string
  ports?: ServicePorts
  checking: boolean
  machine?: string
  /** The port is the user's own: with no command for it, the address says it all. */
  known?: boolean
  /** A port whose command another section shows. */
  without?: number
}) {
  const lines = connectLines(address, ports).filter((line) => line.port !== without)
  if (!lines.length && (known || (without && ports?.length && !checking))) return null
  return (
    <PanelSection title="Connect">
      {lines.length > 0 && (
        <ul className="flex flex-col divide-y divide-divider border-y border-divider">
          {lines.map(({ port, text, href }) => (
            <li key={port} className="flex min-h-11 items-center gap-1">
              <CopyRow value={text} className="-ml-2.5 min-w-0 font-mono text-code" />
              {/* The copy icons stay in one column beside rows that also open. */}
              {href ? (
                <OpenLink href={href} />
              ) : (
                lines.some((line) => line.href) && <span className="size-8 shrink-0" />
              )}
            </li>
          ))}
        </ul>
      )}
      {checking ? (
        <p className="flex items-center gap-2 text-muted-foreground" role="status">
          <CircleNotchIcon className="size-3.5 animate-spin" />
          {machine ? `${machine} is checking which ports are open…` : "Checking which ports are open…"}
        </p>
      ) : (
        !ports?.length && <p className="text-muted-foreground">No common port is open. It may be asleep.</p>
      )}
    </PanelSection>
  )
}

/** The ports a host's address listens on. Managers add ports and ranges, and remove them. */
function Ports({ service }: { service: Service }) {
  const ws = useWorkspace()?.id ?? ""
  const queryClient = useQueryClient()
  const [text, setText] = useState("")
  const added = canonicalPorts(text)
  const problem = addPortsProblem(text, service.ports)
  const ready = Boolean(added) && !problem
  const change = useMutation({
    mutationFn: (next: { add_ports: string[] } | { remove_ports: string[] }) => changePorts(ws, service.id, next),
    onSuccess: async (_, next) => {
      await queryClient.invalidateQueries({ queryKey: ["services"] })
      if ("add_ports" in next) setText("")
    },
  })
  const entries = portEntries(service.ports)
  if (!service.can_manage && !entries.length) return null
  return (
    <PanelSection
      title="Ports"
      info="Open ports are found by themselves. Your computer reaches the ones listed here. Add one if it is missing."
    >
      {entries.length > 0 && (
        <div className="flex flex-wrap gap-1.5">
          {entries.map((entry) => (
            <Badge key={entry} variant="outline" className="h-6 gap-1 font-mono text-code font-normal">
              {entry}
              {service.can_manage && (
                <TextButton
                  aria-label={`Remove port ${entry}`}
                  disabled={change.isPending}
                  onClick={() => change.mutate({ remove_ports: [entry] })}
                  className="-mr-1 rounded-sm p-0.5 text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
                >
                  <XIcon className="size-3" />
                </TextButton>
              )}
            </Badge>
          ))}
          {service.ports_more && <span className="self-center text-muted-foreground">and more</span>}
        </div>
      )}
      {service.can_manage && (
        <form
          className="flex gap-2"
          onSubmit={(event) => {
            event.preventDefault()
            if (added && !problem && !change.isPending) change.mutate({ add_ports: added.split(",") })
          }}
        >
          <Input
            aria-label="Ports to add"
            aria-invalid={Boolean(problem)}
            placeholder="8096 or 53/udp"
            value={text}
            onChange={(event) => {
              change.reset()
              setText(event.target.value)
            }}
            autoComplete="off"
            className="h-8 max-w-52 font-mono"
          />
          <Button type="submit" size="lg" disabled={!ready || change.isPending}>
            {change.isPending ? "Adding…" : "Add port"}
          </Button>
        </form>
      )}
      {(problem || change.isError) && <FieldError>{problem ?? <ErrorMessage error={change.error} />}</FieldError>}
    </PanelSection>
  )
}

function DeviceApps({
  service,
  siblings,
  onOpen,
  onNewApp,
}: {
  service: Service
  siblings: {
    data?: { items: Service[] }
    isPending: boolean
    isError: boolean
    error: Error | null
    refetch: () => unknown
  }
  onOpen: (id: string) => void
  onNewApp?: () => void
}) {
  const count = service.app_count ?? 0
  if (!onNewApp && !count) return null
  const apps = (siblings.data?.items ?? []).filter((item) => item.on?.id === service.id)
  return (
    <PanelSection
      title="Apps"
      action={
        onNewApp && (
          <Button variant="outline" size="lg" onClick={onNewApp}>
            <PlusIcon data-icon="inline-start" />
            New app
          </Button>
        )
      }
    >
      {count > 0 &&
        (siblings.isPending ? (
          <ListSkeleton rows={Math.min(count, 6)} detail="w-12" />
        ) : siblings.isError ? (
          <LoadError what="apps" error={siblings.error} retry={() => void siblings.refetch()} />
        ) : (
          apps.length > 0 && (
            <ul className="-mx-3 flex flex-col divide-y divide-divider border-y border-divider">
              {apps.map((app) => (
                <li key={app.id}>
                  <button
                    type="button"
                    onClick={() => onOpen(app.id)}
                    className="flex min-h-11 w-full items-center justify-between gap-4 px-3 text-left outline-none hover:bg-surface focus-visible:ring-2 focus-visible:ring-ring/30"
                  >
                    <span className="min-w-0 truncate font-medium">{app.name}</span>
                    <span className="shrink-0 font-mono text-code text-muted-foreground">{app.port}</span>
                  </button>
                </li>
              ))}
            </ul>
          )
        ))}
    </PanelSection>
  )
}

function Wake({ service, offline }: { service: Service; offline: boolean }) {
  const wake = useWake(service)
  if (!service.mac)
    return (
      <PanelSection title="Wake">
        <p className="text-muted-foreground">
          Turn {service.name} on once so {service.machine_alias} can learn how to wake it.
        </p>
      </PanelSection>
    )
  const waiting = wake.isPending || service.wake?.state === "waiting"
  return (
    <PanelSection title="Wake">
      <div className="flex items-center justify-between gap-4">
        <p className="text-muted-foreground">
          Network card <span className="font-mono text-code whitespace-nowrap">{service.mac}</span>
        </p>
        <Button variant="outline" size="lg" disabled={offline || waiting} onClick={() => wake.mutate()}>
          <PowerIcon data-icon="inline-start" />
          {waiting && !offline ? "Waking…" : "Wake"}
        </Button>
      </div>
      <p className="text-xs text-muted-foreground">
        Works only if Wake-on-LAN is on in the device’s settings, usually over a cable.
      </p>
      {!offline && <WakeResult service={service} />}
    </PanelSection>
  )
}

/** What became of the last wake: the publishing machine checks whether the device came on. */
function WakeResult({ service }: { service: Service }) {
  const { state } = service.wake ?? {}
  if (!state) return null
  return (
    <div role="status" className="flex flex-col gap-2">
      {state === "waiting" && (
        <p className="flex items-center gap-2 text-muted-foreground">
          <CircleNotchIcon className="size-3.5 animate-spin" />
          Checking for {service.name}…
        </p>
      )}
      {state === "on" && <p>{service.name} is on.</p>}
      {state === "not_sent" && (
        <p data-sentence>
          {service.machine_alias} could not send the wake packet. Try again, or check its log for details.
        </p>
      )}
      {state === "no_answer" && (
        <>
          <p>{service.name} did not wake up.</p>
          <ol className="flex list-decimal flex-col gap-1 pl-4 text-muted-foreground">
            <li>
              Wake-on-LAN is off in its BIOS/UEFI or system settings (Windows: network adapter, Power Management; NAS:
              power settings).
            </li>
            <li>It is on Wi-Fi; most devices only wake by cable.</li>
            <li>It was unplugged or has no standby power.</li>
          </ol>
        </>
      )}
    </div>
  )
}

/**
 * Who reaches it: its publisher, until an access rule allows others. Owners and admins see who that is by name, and get to
 * the rule in a click.
 */
function Access({ service, denied }: { service: Service; denied?: boolean }) {
  const workspace = useWorkspace()
  const me = useApiQuery(meQuery).data
  const { date } = useTimeFormat()
  const mine = service.created_by.id === me?.id
  const who = mine ? "You" : service.created_by.display_name || "Someone"
  const target = policyTarget(service)
  const team = workspace?.kind === "team"
  const admin = workspace?.role === "owner" || workspace?.role === "admin"
  const named = team && admin && !denied && Boolean(target)
  const reach = useApiQuery({ ...serviceReachQuery(workspace?.id ?? "", target ?? ""), enabled: named })
  const names = useApiQuery({ ...policyQuery(workspace?.id ?? ""), enabled: named }).data?.names
  // Only the viewer: the sentence below also says how that changes.
  const others = reach.data && !(reach.data.length === 1 && madeBy(reach.data[0], "", me?.email) === "You")
  return (
    <PanelSection title="Who can reach it">
      <div className="flex items-center justify-between gap-4">
        <p className="text-muted-foreground" data-service-reach>
          {names && others
            ? peopleLine(reach.data ?? [], names, me?.email)
            : denied
              ? `You can’t reach it yet: an access rule must allow you.${admin ? "" : " Ask a workspace owner or admin."}`
              : service.kind === "port"
                ? team
                  ? "Everyone who may use this port"
                  : "Only you"
                : !team
                  ? "Only you"
                  : mine
                    ? "Only you, until an access rule allows others"
                    : `${who}, and whoever an access rule allows`}
        </p>
        {team && admin && target && (
          <Button
            variant="outline"
            size="lg"
            render={<Link href={allowRuleHref(workspace.id, "private_access", target)} />}
            nativeButton={false}
          >
            {denied ? "Allow access" : "Allow others"}
          </Button>
        )}
      </div>
      <p className="text-xs text-muted-foreground">
        {team ? `${who} published it on` : "Published on"} {date(service.created_at, "day")}
      </p>
    </PanelSection>
  )
}

/** One address in the subnet's range, to offer it an address of its own. For IPv6 only the form is checked; the server decides. */
function inRange(ip: string, subnet: string | undefined): boolean {
  const number = (text: string) => {
    const parts = text.split(".").map(Number)
    return parts.length === 4 &&
      parts.every((part, i) => Number.isInteger(part) && part >= 0 && part < 256 && text.split(".")[i] !== "")
      ? parts.reduce((sum, part) => sum * 256 + part, 0)
      : undefined
  }
  const [base, bits] = (subnet ?? "").split("/")
  if (base.includes(":")) return /^[0-9a-f]*:[0-9a-f:]+$/i.test(ip)
  const [host, first] = [number(ip), number(base)]
  return host !== undefined && first !== undefined && host >= first && host < first + 2 ** (32 - Number(bits))
}

/** The hosts of a published subnet that have an address. Typing an IP that isn't listed gives that host one. */
function SubnetHosts({ service, onOpen }: { service: Service; onOpen: (host: SubnetHost) => void }) {
  const config = useApiQuery(clientConfigQuery).data
  const ws = useWorkspace()?.id ?? ""
  const queryClient = useQueryClient()
  const [search, setSearch] = useState("")
  const q = useDeferredValue(search.trim())
  // Not in the URL: ?page= there is the list's under this panel.
  const [paged, setPaged] = useState({ q, page: 1 })
  const page = paged.q === q ? paged.page : 1
  // Publishing starts a scan (at most two minutes); its first hosts are shown as they come.
  const { now } = useTimeFormat(10_000)
  const scanning = now > 0 && now - Date.parse(service.created_at) < 120_000
  const hosts = useApiQuery(subnetHostsQuery(ws, service.id, q, page, scanning && !q))
  const items = hosts.data?.items ?? []
  const add = useMutation({
    mutationFn: (ip: string) => addSubnetHost(ws, service.id, ip),
    onSuccess: async (host) => {
      setSearch("")
      onOpen(host)
      await queryClient.invalidateQueries({ queryKey: ["services"] })
    },
  })
  const addable =
    inRange(q, service.target) && hosts.isSuccess && !hosts.isPlaceholderData && !items.some((host) => host.ip === q)
  const none = hosts.data?.total === 0 && !q
  // The example names a device that is there: the first listed, whatever is searched for now.
  const first = useApiQuery(subnetHostsQuery(ws, service.id, "", 1, false)).data?.items[0]
  const example = first?.ip ?? firstInRange(service.target)
  const loading = <ListSkeleton rows={Math.min(service.host_count || 3, 12)} detail="w-40" />
  return (
    <>
      <PanelSection title="Devices">
        <SearchField
          value={search}
          onChange={(next) => {
            add.reset()
            setSearch(next)
          }}
          placeholder="Search name or IP"
        />
        {hosts.isPending ? (
          loading
        ) : hosts.isError ? (
          <LoadError what="devices" error={hosts.error} retry={() => hosts.refetch()} instead={loading} />
        ) : (
          <>
            {(items.length > 0 || addable) && (
              <ul className="-mx-3 flex flex-col divide-y divide-divider border-y border-divider">
                {items.map((host) => (
                  <li
                    key={host.service_id ?? host.ip}
                    className={cn(
                      "relative flex min-h-14 items-center gap-4 px-3 py-2 hover:bg-surface",
                      host.last_seen && "text-muted-foreground",
                    )}
                  >
                    <div className="flex min-w-0 flex-1 flex-col items-start">
                      <CopyText
                        value={host.address}
                        title={computerTitle}
                        className="font-mono text-code font-medium"
                      />
                      {phoneAddress(host.address) && (
                        <CopyText
                          value={phoneAddress(host.address)!}
                          title={phoneTitle}
                          className="font-mono text-xs text-muted-foreground"
                        />
                      )}
                      <button
                        type="button"
                        onClick={() => onOpen(host)}
                        className="max-w-full truncate rounded-sm text-left text-xs text-muted-foreground outline-none after:absolute after:inset-0 focus-visible:ring-2 focus-visible:ring-ring/30"
                      >
                        {host.name ? `${host.name} · ${host.ip}` : host.ip}
                      </button>
                    </div>
                    {host.last_seen ? (
                      <span className="relative shrink-0 whitespace-nowrap">
                        Last seen <Time iso={host.last_seen} relative />
                      </span>
                    ) : (
                      <span
                        className={`max-w-[45%] truncate ${host.ports.length ? "font-mono text-code" : "text-muted-foreground"}`}
                      >
                        {portsText(host.ports, host.ports_checking, host.ports_more)}
                      </span>
                    )}
                  </li>
                ))}
                {addable && (
                  <li className="flex min-h-14 items-center gap-4 px-3">
                    <span className="min-w-0 flex-1">
                      <span className="font-mono text-code">{q}</span>{" "}
                      <span className="text-muted-foreground">not found yet</span>
                    </span>
                    <Button variant="outline" size="lg" disabled={add.isPending} onClick={() => add.mutate(q)}>
                      <PlusIcon data-icon="inline-start" />
                      {add.isPending ? "Adding…" : "Add device"}
                    </Button>
                  </li>
                )}
              </ul>
            )}
            {add.isError && (
              <p className="text-destructive">
                <ErrorMessage error={add.error} />
              </p>
            )}
            {none && (
              <p className="flex items-center gap-2 py-6 text-muted-foreground" role="status">
                {scanning && <CircleNotchIcon className="size-3.5 animate-spin" />}
                {scanning
                  ? `${service.machine_alias} is looking for devices…`
                  : "None found yet. Type an IP to add one."}
              </p>
            )}
            {q && !items.length && !addable && (
              <p className="py-6 text-center text-muted-foreground">No devices match</p>
            )}
            <ListPager
              page={page}
              size={subnetHostPageSize}
              total={hosts.data?.total ?? 0}
              go={(next) => setPaged({ q, page: next })}
            />
          </>
        )}
      </PanelSection>
      <PanelSection title="SSH by a device’s own IP">
        <CommandBlock command={`ssh user@${sshName(hostName(service, example), config)}`} />
      </PanelSection>
    </>
  )
}

function SubnetHostDetail({
  service,
  host: opened,
  onPublish,
}: {
  service: Service
  host: SubnetHost
  onPublish?: () => void
}) {
  const config = useApiQuery(clientConfigQuery).data
  const ws = useWorkspace()?.id ?? ""
  usePortCheck(service, opened.ip, true)
  // Read again: the row that opened it is a picture of that moment.
  const live = useApiQuery(subnetHostsQuery(ws, service.id, opened.ip, 1))
  const host = live.data?.items.find((item) => item.ip === opened.ip) ?? opened
  // The device's computer IP answers only on the ports Paperboat knows for it.
  const sshByIp = host.address && hasPort(host.ports, 22) ? host.address : undefined
  return (
    <>
      <Address address={host.address} />
      <Connect
        address={host.address}
        ports={host.ports}
        checking={host.ports_checking}
        machine={service.machine_alias}
        without={sshByIp ? 22 : undefined}
      />
      {host.ports.length > 0 && (
        <PanelSection title="Ports">
          <div className="flex flex-wrap gap-1.5">
            {portEntries(host.ports).map((entry) => (
              <Badge key={entry} variant="outline" className="h-6 font-mono text-code font-normal">
                {entry}
              </Badge>
            ))}
            {host.ports_more && <span className="self-center text-muted-foreground">and more</span>}
          </div>
        </PanelSection>
      )}
      <PanelSection title="SSH">
        <CommandBlock command={`ssh user@${sshName(hostName(service, host.ip), config)}`} />
        {sshByIp && <CommandBlock command={`ssh user@${sshByIp}`} />}
      </PanelSection>
      {onPublish && (
        <PanelSection title="Give it a name">
          <div className="flex items-center justify-between gap-4">
            <p className="text-muted-foreground">Then it opens in a browser too.</p>
            <Button variant="outline" size="lg" onClick={onPublish}>
              Publish
            </Button>
          </div>
        </PanelSection>
      )}
    </>
  )
}
