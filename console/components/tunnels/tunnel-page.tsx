"use client"

import { StatusDot, WithDot } from "@/components/status-dot"
import { HoverTip } from "@/components/hover-tip"
import {
  CircleNotchIcon,
  MagnifyingGlassIcon,
  PauseIcon,
  PushPinIcon,
  PlayIcon,
  ShieldWarningIcon,
  StopIcon,
  WarningCircleIcon,
} from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useRouter } from "next/navigation"
import { useEffect, useRef } from "react"
import { useApiQuery } from "@/lib/api"
import { toast } from "sonner"
import {
  addressChangeReason,
  hostOf,
  isPrivatePort,
  isTemporary,
  isWebAddress,
  originLabel,
  routesQuery,
  tunnelAddress,
  tunnelHealthQuery,
  tunnelQuery,
  type Tunnel,
} from "@/lib/tunnels"
import { BindingDns } from "@/components/domains/binding-dns"
import { Detail } from "@/components/detail"
import { CrumbLink, Crumb, PageHeader } from "@/components/page-header"
import { Time } from "@/components/time"
import { AccessKeys, createKey } from "@/components/tunnels/access-keys"
import { AccessValue } from "@/components/tunnels/access-value"
import { isPort } from "@/components/tunnels/free-browser-gate"
import { isPortRoute } from "@/components/tunnels/port-service"
import { useTunnelActions } from "@/components/tunnels/tunnel-actions"
import { ChangeAddress } from "@/components/tunnels/tunnel-address"
import { TunnelTitle } from "@/components/tunnels/tunnel-rename"
import { IpRules } from "@/components/tunnels/ip-rules"
import { ShareWithTeam } from "@/components/tunnels/share-with-team"
import { addHostname, HostnamesLoading, RenewalFailed, TunnelHostnames } from "@/components/tunnels/tunnel-hostnames"
import { portRows, portService, PortTarget, TunnelPorts } from "@/components/tunnels/tunnel-ports"
import { TrustCertificate } from "@/components/tunnels/trust-certificate"
import { endedAt, TunnelDot, tunnelWords, tunnelState } from "@/components/tunnels/tunnel-status"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { Skeleton } from "@/components/ui/skeleton"
import { DangerRow, DangerZone, Section, SectionHeading, SettingRow } from "@/components/section"
import { ErrorMessage } from "@/components/error-reference"
import { useRemember } from "@/lib/recents"
import { useCount } from "@/lib/last-count"
import { LinkActions, LinkAddress, LinkHeader, OnMachine } from "@/components/tunnels/link-page"
import { KeptPart, KeptWidth } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"

/** A tunnel's page; a temporary one stops being one once it is made permanent, and its page follows. */
export function TunnelPage({ id }: { /** Undefined in the static shell. */ id?: string }) {
  const client = useQueryClient()
  const query = useApiQuery({
    ...tunnelQuery(id ?? ""),
    enabled: Boolean(id),
    // Opened from a list, it is known already.
    placeholderData: () =>
      client
        .getQueriesData<{ items: Tunnel[] }>({ queryKey: ["tunnels"] })
        .flatMap(([, page]) => page?.items ?? [])
        .find((each) => each.id === id),
  })
  const tunnel = query.data
  useRemember(tunnel && { type: "tunnel", id: tunnel.id, name: tunnel.name, href: `/tunnels/${tunnel.id}` })

  return (
    <>
      <PageHeader>
        <CrumbLink href="/tunnels">Tunnels</CrumbLink>
        {tunnel ? <Crumb>{tunnel.name}</Crumb> : <TextSkeleton className="w-24" />}
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-10 px-4 py-6 md:px-8 md:py-8">
        {query.isError ? (
          <div className="flex flex-col items-center gap-4 py-24 text-center text-sm text-muted-foreground">
            <ErrorMessage error={query.error} />
            <Button variant="outline" render={<Link href="/tunnels" />} nativeButton={false}>
              All tunnels
            </Button>
          </div>
        ) : !tunnel ? (
          <LoadingTunnel />
        ) : (
          <Loaded tunnel={tunnel} />
        )}
      </main>
    </>
  )
}

/** The kind of tunnel this one was the last time, with the sections it had; a lasting website's is the usual one. */
function LoadingTunnel() {
  const hostnames = useCount("hostnames", undefined, 1)
  const keys = useCount("keys", undefined)
  const teams = useCount("teams", undefined)
  const over = useCount("over", undefined) === 1
  const temporary = useCount("temporary", undefined) === 1
  const web = useCount("web", undefined, 1) === 1
  const region = useCount("region", undefined, 1) === 1
  const line = (key: number, height = "h-12", beside?: React.ReactNode) => (
    <div key={key} className={`flex ${height} items-center justify-between gap-4 border-b border-divider`}>
      <TextSkeleton className="w-48" />
      {beside}
    </div>
  )
  const lines = (count: number, height?: string, beside?: React.ReactNode) =>
    Array.from({ length: count }, (_, index) => line(index, height, beside))
  return (
    // The real buttons and headings, which answer once the tunnel is here.
    <div inert className="contents">
      <LinkHeader
        title={!temporary && <TextSkeleton line={over ? "text-xl" : "text-2xl"} className="w-48" />}
        link={<TextSkeleton line={temporary ? "text-xl" : over ? "text-base" : "h-8 text-base"} className="w-72" />}
        state={
          <span className="flex h-[1lh] items-center">
            <KeptWidth name="state" className="h-[0.8em] w-28" />
          </span>
        }
      >
        {!over && (
          <>
            {temporary ? (
              <DangerButton>
                <StopIcon data-icon="inline-start" />
                Stop
              </DangerButton>
            ) : (
              <Button variant="outline" size="lg">
                <PauseIcon data-icon="inline-start" />
                Pause
              </Button>
            )}
            {web && (
              <Button variant="outline" size="lg">
                <MagnifyingGlassIcon data-icon="inline-start" />
                See requests
              </Button>
            )}
            <LinkActions href="https://" />
          </>
        )}
      </LinkHeader>
      <KeptPart name="notices" />
      {!over && (
        <>
          {web && !temporary && (
            <Section title="Public hostnames" action={addHostname()}>
              <HostnamesLoading rows={hostnames} />
            </Section>
          )}
          {web && <Section title="Who can open it">{line(0)}</Section>}
          <KeptPart name="ports" />
        </>
      )}
      {!over && keys > 0 && (
        <Section title="Access keys" action={createKey()}>
          <p className="border-b border-divider py-3 text-sm text-muted-foreground">
            For scripts and webhooks that can’t sign in.
          </p>
          {lines(keys - 1, "h-12", <TextSkeleton className="mr-11 w-28" />)}
        </Section>
      )}
      {!over && <IpRules />}
      {!over && teams > 0 && (
        <Section title="Team">
          <SettingRow label={<TextSkeleton className="w-40" />} description={<TextSkeleton className="w-64" />}>
            <Skeleton className="h-8 w-16" />
          </SettingRow>
        </Section>
      )}
      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          {["Forwards to", region && "Region", "Created", over ? "Ended" : "Ends", "ID"].map(
            (label) =>
              label && (
                <Detail key={label} label={label} mono={label === "Forwards to"}>
                  <TextSkeleton line="" className="w-32" />
                </Detail>
              ),
          )}
        </dl>
      </section>
    </div>
  )
}

/**
 * A tunnel, laid out like a machine's Overview: who and where it serves, the hostnames it publishes (Cloudflare's
 * "public hostnames"), and deletion. A temporary one has its address as its title and is stopped instead of paused or
 * deleted. Once either kind ended, only its facts are left.
 */
function Loaded({ tunnel }: { tunnel: Tunnel }) {
  const router = useRouter()
  const { toggle, makePermanent, keeping, paused, over, dialogs, openDelete } = useTunnelActions(tunnel, {
    onDeleted: () => router.push("/tunnels"),
  })
  const temporary = isTemporary(tunnel)
  const address = tunnelAddress(tunnel)
  const routes = useApiQuery(routesQuery(tunnel.id)) // the same query as TunnelHostnames below
  const hostnames = routes.data?.filter((route) => !isPortRoute(route)) ?? []
  const web = !isPort(tunnel) || hostnames.length > 0
  const ports = portRows(routes.data ?? [])
  // A tunnel that is one port has one address: it stands on top, and there is no list. Turned off (with pb), it is listed to turn on.
  const listed = ports.length > 1 || ports.some(({ route }) => web || route.desired_state === "disabled")

  const words = tunnelWords(tunnel, over, true)
  // For LoadingTunnel the next time.
  useCount("over", Number(over))
  useCount("temporary", Number(temporary))
  useCount("web", routes.data && Number(web))
  useCount("region", Number(Boolean(tunnel.region)))

  return (
    <>
      <LinkHeader
        title={
          !temporary &&
          (over ? (
            <h1 className="flex min-w-0 text-xl font-semibold">
              <WithDot capitals dot={<TunnelDot tunnel={tunnel} over />}>
                <span className="truncate">{tunnel.name}</span>
              </WithDot>
            </h1>
          ) : (
            <TunnelTitle tunnel={tunnel} dot={<TunnelDot tunnel={tunnel} over={false} />} />
          ))
        }
        link={
          !temporary ? (
            (web || !listed) &&
            (over ? (
              <span className="truncate font-mono text-muted-foreground" title={hostOf(address)}>
                {hostOf(address)}
              </span>
            ) : (
              <AddressValue tunnel={tunnel} />
            ))
          ) : (
            <h1 className="flex min-w-0 text-xl font-semibold">
              <WithDot dot={<TunnelDot tunnel={tunnel} over={over} />} className="font-mono">
                {over || !address ? (
                  <span className="truncate font-mono text-muted-foreground" title={hostOf(address)}>
                    {hostOf(address) || "Ended tunnel"}
                  </span>
                ) : (
                  <LinkAddress href={address} />
                )}
              </WithDot>
            </h1>
          )
        }
        state={
          <KeptWidth name="state">
            <span className="inline-flex max-w-full flex-wrap items-center gap-x-2 gap-y-1">
              {words && <span>{words}</span>}
              {temporary ? (
                <>
                  {words && <span aria-hidden>·</span>}
                  <span>
                    <span className="font-mono text-code">{originLabel(tunnel.target)}</span>{" "}
                    <OnMachine id={tunnel.created_by_host_id} />
                  </span>
                </>
              ) : (
                <OnMachine id={tunnel.created_by_host_id} />
              )}
              {!over && (tunnel.expires_at || temporary) && (
                <>
                  <span aria-hidden>·</span>
                  <span>
                    {tunnel.expires_at ? (
                      <>
                        ends <Time iso={tunnel.expires_at} relative />
                      </>
                    ) : (
                      "until stopped"
                    )}
                  </span>
                </>
              )}
            </span>
          </KeptWidth>
        }
      >
        {!over && (
          <>
            {temporary && (
              <DangerButton onClick={openDelete}>
                <StopIcon data-icon="inline-start" />
                Stop
              </DangerButton>
            )}
            {(!temporary || paused) && (
              <Button variant="outline" size="lg" onClick={() => toggle.mutate()} disabled={toggle.isPending}>
                {paused ? <PlayIcon data-icon="inline-start" /> : <PauseIcon data-icon="inline-start" />}
                {paused ? "Resume" : "Pause"}
              </Button>
            )}
            {makePermanent && (
              <Button variant="outline" size="lg" onClick={makePermanent} disabled={keeping}>
                <PushPinIcon data-icon="inline-start" />
                Make permanent
              </Button>
            )}
            {isWebAddress(address) && (
              <Button
                variant="outline"
                size="lg"
                render={<Link href={`/tunnels/${encodeURIComponent(tunnel.id)}/inspect`} />}
                nativeButton={false}
              >
                <MagnifyingGlassIcon data-icon="inline-start" />
                See requests
              </Button>
            )}
            {address && (web || !listed) && <LinkActions href={address} command={isPrivatePort(tunnel)} />}
          </>
        )}
      </LinkHeader>

      <KeptPart name="notices" className="gap-10">
        {temporary && <TemporaryHostnames tunnel={tunnel} over={over} />}
        {!over && (
          <>
            <PlanPauseNotice tunnel={tunnel} />
            <HealthNotice tunnel={tunnel} />
            <FloodNotice tunnel={tunnel} />
          </>
        )}
      </KeptPart>

      {!over && (
        <>
          {/* A TCP or UDP address has no hostnames, and nobody signs in to it: both are a website's. */}
          {web && (
            <>
              {!temporary && <TunnelHostnames tunnel={tunnel} />}
              <Section title="Who can open it">
                <AccessValue link={tunnel} />
              </Section>
            </>
          )}
          <KeptPart name="ports">{listed && <TunnelPorts tunnel={tunnel} rows={ports} />}</KeptPart>

          <AccessKeys link={tunnel} />

          <IpRules id={tunnel.id} />

          <ShareWithTeam id={tunnel.id} ownerTeam={tunnel.owner_team_id} attached={tunnel.attached_team_ids} />
        </>
      )}

      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          <Detail label="Forwards to" mono control={!web && !over}>
            {routes.isPending ? (
              <TextSkeleton line="" className="w-32" />
            ) : !over && !listed && ports.length ? (
              <PortTarget tunnel={tunnel} row={ports[0]} />
            ) : (
              // One per service: hostnames of a tunnel can lead to several.
              [...new Set([...hostnames.map((route) => originLabel(route.origin)), ...ports.map(portService)])].join(
                ", ",
              )
            )}
          </Detail>
          {tunnel.region && <Detail label="Region">{tunnel.region.name}</Detail>}
          <Detail label="Created">
            <Time iso={tunnel.created_at} />
          </Detail>
          <Detail label={over ? "Ended" : "Ends"}>
            {over ? (
              <Time iso={endedAt(tunnel)} />
            ) : tunnel.expires_at ? (
              <Time iso={tunnel.expires_at} />
            ) : temporary ? (
              "When stopped"
            ) : (
              "Never"
            )}
          </Detail>
          <Detail label="ID" mono copy={tunnel.id}>
            {tunnel.id}
          </Detail>
        </dl>
      </section>

      {!temporary && !over && (
        <DangerZone>
          <DangerRow
            title="Delete tunnel"
            description={
              web ? "Its address and public hostnames stop working for good." : "Its address stops working for good."
            }
            action="Delete"
            onAction={openDelete}
          />
        </DangerZone>
      )}
      {dialogs}
    </>
  )
}

const domainStates: Record<string, string> = {
  ready: "Ready",
  conflict: "Needs attention",
  dns_error: "Needs attention",
  tls_error: "Needs attention",
  expired: "Expired",
  quarantined: "Blocked",
}

/** The hostnames a temporary tunnel was made with: they go with it, so they are only listed. */
function TemporaryHostnames({ tunnel, over }: { tunnel: Tunnel; over: boolean }) {
  if (!tunnel.domains?.length) return null
  return (
    <Section title="Domains">
      {tunnel.domains.map((domain) => (
        <div
          key={domain.id}
          className="flex min-h-12 items-center justify-between gap-4 border-b border-divider text-sm"
        >
          {over ? (
            <span className="min-w-0 truncate font-mono text-code text-muted-foreground">{domain.hostname}</span>
          ) : (
            <WithDot
              dot={domain.state === "ready" && <HoverTip label="Ready" content={<StatusDot online />} />}
              className="font-mono text-code"
            >
              <LinkAddress href={`https://${domain.hostname}`} className="text-code" />
            </WithDot>
          )}
          {!over && (
            <span className="flex shrink-0 items-center gap-3 text-muted-foreground">
              <BindingDns hostname={domain.hostname} />
              {domain.state !== "ready" && (domainStates[domain.state] ?? "Setting up")}
              <RenewalFailed domain={domain} />
            </span>
          )}
        </div>
      ))}
    </Section>
  )
}

/** Why the plan paused it, and the ways to run it again. */
function PlanPauseNotice({ tunnel }: { tunnel: Tunnel }) {
  if (!tunnel.paused_by_plan) return null
  // Free has room for web tunnels, not for public TCP and UDP ports (shared/tunnelv1 RunsOnFree).
  const web = !tunnel.protocols?.some((protocol) => protocol === "tcp" || protocol === "udp")
  return (
    <div className="flex items-center gap-3 rounded-lg bg-surface p-4 text-sm">
      <PauseIcon weight="fill" className="size-4 shrink-0 self-start text-muted-foreground" />
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <p className="font-medium">Paused: over the Free plan’s limit</p>
        <p className="text-muted-foreground">
          It starts again by itself when you upgrade.
          {web && " To run it on Free, pause another tunnel and resume this one."}
        </p>
      </div>
      <Button nativeButton={false} render={<a href={tunnel.upgrade_url || "/billing"} />}>
        Upgrade
      </Button>
    </div>
  )
}

/**
 * When a running tunnel isn't healthy, the server's own explanation and the fix it suggests.
 * A person's own pause is a choice, not a problem, so it gets no notice.
 */
function HealthNotice({ tunnel }: { tunnel: Tunnel }) {
  const problem = tunnel.desired_state === "active" && !tunnelState(tunnel).healthy
  const health = useApiQuery(tunnelHealthQuery(tunnel.id)) // the same query as FloodNotice below
  // A UDP tunnel works over TCP too, only slower: said although nothing is broken.
  const slow = health.data?.dimensions?.edge?.code === "udp_over_tcp"
  if (!health.data || (!slow && (!problem || health.data.overall_code === "ready"))) return null
  return (
    <div className="flex items-start gap-3 rounded-lg bg-surface p-4 text-sm">
      <WarningCircleIcon weight="fill" className="mt-0.5 size-4 shrink-0 text-destructive" />
      <div className="flex min-w-0 flex-col gap-0.5">
        <p className="font-medium">{health.data.summary}</p>
        {health.data.repair_action && <p className="text-muted-foreground">{health.data.repair_action}</p>}
        {health.data.untrusted_certificate && (
          <div className="mt-2 flex flex-col items-start gap-2">
            <TrustCertificate id={tunnel.id} />
          </div>
        )}
      </div>
    </div>
  )
}

/** Traffic Paperboat's edge refused to protect the edge from floods; nothing shows while there is none. */
function FloodNotice({ tunnel }: { tunnel: Tunnel }) {
  const flood = useApiQuery(tunnelHealthQuery(tunnel.id)).data?.flood_protection
  if (!flood) return null
  return (
    <div className="flex items-start gap-3 rounded-lg bg-surface p-4 text-sm" data-flood-protection>
      <ShieldWarningIcon className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
      <div className="flex min-w-0 flex-col gap-0.5">
        <p className="font-medium">
          {flood.refused} {flood.refused === 1 ? "request or packet" : "requests or packets"} refused since{" "}
          <Time iso={flood.since} />
        </p>
        <p className="text-muted-foreground">{flood.summary}</p>
      </div>
    </div>
  )
}

/** The managed address and its pencil, with how a move to a new one is going. */
function AddressValue({ tunnel }: { tunnel: Tunnel }) {
  const change = tunnel.address_change
  useAddressMoveDone(tunnel)
  return (
    <div className="flex min-w-0 flex-col gap-1" data-address-change={change?.state ?? "none"}>
      <div className="flex min-w-0 items-center gap-1">
        <LinkAddress href={tunnelAddress(tunnel)} />
        {/* A TCP or UDP address is its region's, not a name to choose. */}
        {isWebAddress(tunnel.stable_endpoint) && !isPrivatePort(tunnel) && (
          <ChangeAddress tunnel={tunnel} disabled={change?.state === "moving"} />
        )}
      </div>
      {change?.state === "moving" && (
        <p className="flex items-center gap-1.5 text-sm text-muted-foreground" role="status">
          <CircleNotchIcon className="size-3.5 shrink-0 animate-spin" aria-hidden />
          <span className="min-w-0 break-words" data-sentence>
            Moving to <span className="font-mono text-code">{change.hostname}</span>… The current address keeps working
            until the new one is ready.
          </span>
        </p>
      )}
      {change?.state === "failed" && (
        <p className="flex items-start gap-1.5 text-sm text-destructive" role="alert">
          <WarningCircleIcon className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0 break-words" data-sentence>
            Moving to <span className="font-mono text-code">{change.hostname}</span> failed.{" "}
            {addressChangeReason(change.reason_code)} The address is unchanged.
          </span>
        </p>
      )}
    </div>
  )
}

/** Says once that a move finished: the tunnel was moving, and now has its new address. */
function useAddressMoveDone(tunnel: Tunnel) {
  const before = useRef<{ moving: string | null; host: string }>({ moving: null, host: hostOf(tunnel.stable_endpoint) })
  const host = hostOf(tunnel.stable_endpoint)
  const moving = tunnel.address_change?.state === "moving" ? tunnel.address_change.hostname : null
  useEffect(() => {
    const previous = before.current
    if (previous.moving && !moving && host !== previous.host) {
      toast.success("Address changed", { description: `The tunnel is now at ${host}.` })
    }
    before.current = { moving, host }
  }, [moving, host])
}
