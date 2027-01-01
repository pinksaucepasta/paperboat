"use client"

import { TextSkeleton } from "@/components/skeletons"
import { useCount } from "@/lib/last-count"
import { StatusDot, WithDot } from "@/components/status-dot"
import { Time } from "@/components/time"
import { HoverTip } from "@/components/hover-tip"
import {
  PencilSimpleIcon,
  PlusIcon,
  PowerIcon,
  SlidersHorizontalIcon,
  TrashIcon,
  WarningCircleIcon,
} from "@phosphor-icons/react"
import { ArrowRightIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState, type ReactNode } from "react"
import { useApiQuery, useMachine, useWorkspace } from "@/lib/api"
import {
  addDomain,
  createRoute,
  deleteRoute,
  domainsQuery,
  hostOf,
  isWebAddress,
  originLabel,
  patchRoute,
  removeDomain,
  removeRouteById,
  routeName,
  routesQuery,
  subdomainAvailabilityQuery,
  tunnelKeys,
  type RouteInput,
  type Tunnel,
  type TunnelDomain,
  type TunnelRoute,
} from "@/lib/tunnels"
import { onlyPort, webScheme } from "@/lib/service-commands"
import { allServicesQuery } from "@/lib/services"
import { usableDomains, workspaceDomainsQuery } from "@/lib/workspace-domains"
import { cn } from "@/lib/utils"
import { useDebounced } from "@/hooks/use-debounced"
import { Choice } from "@/components/choice"
import { FixedField } from "@/components/crumb-picker"
import { TextButton } from "@/components/text-button"
import { canForwardTo, MachineChoice } from "@/components/tunnels/machine-choice"
import { nameProblem, nameRules, ownNamePattern, useOurDomain } from "@/components/tunnels/link-settings"
import { FieldName } from "@/components/fields"
import {
  examplePorts,
  isPortRoute,
  likelyProtocol,
  needsConfirmation,
  ProtocolChoice,
  publicPort,
  RegionChoice,
  useRegion,
  MorePorts,
  ServiceChoice,
  useFullPlan,
  type Service,
} from "@/components/tunnels/port-service"
import { ConfirmAction } from "@/components/list-toolbar"
import { RowMenus, type Entry } from "@/components/row-menus"
import { BindingDns } from "@/components/domains/binding-dns"
import { DomainsLink } from "@/components/domains/domains-link"
import { AddressInput, hostnameOf, splitHostname, type Address } from "@/components/domains/hostname-input"
import { Section } from "@/components/section"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { isLimitReached, LimitReached } from "@/components/limit-reached"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { RouteRulesDialog } from "@/components/tunnels/tunnel-route-rules"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/*
 * A tunnel's public hostnames, each sending one hostname (and optionally a path) to one service. The server keeps a
 * route and, for your own domain, a domain binding with its certificate; here they are one row, added and removed
 * together. Websites only: a TCP or UDP port has the one address of its region (tunnel-ports.tsx).
 */

/** The hostname a route answers, as people write it. */
export function routeHost(route: TunnelRoute) {
  const match = route.host_match
  if (match.type === "catch_all") return "Any other hostname"
  if (match.type === "one_label_wildcard") return `*.${(match.hostname ?? "").replace(/^\*\./, "")}`
  return match.hostname ?? ""
}

/** One address of the tunnel: a hostname on a route. */
type AddressRow = {
  route: TunnelRoute
  domain?: TunnelDomain
  /** The row is one more hostname on the route: removing it removes only that hostname. */
  alias?: boolean
}

function addressRows(routes: TunnelRoute[], domains: TunnelDomain[] = []) {
  return routes
    .filter((route) => !isPortRoute(route))
    .sort((a, b) => a.priority - b.priority)
    .flatMap((route): AddressRow[] => {
      // The tunnel binds a hostname once, whichever of its paths got the binding.
      const own = domains.find((domain) => domain.hostname === route.host_match.hostname)
      // Hostnames bound to this route that no path answers by name (pb tunnel create --domain adds them to the default route).
      const aliases = domains.filter(
        (domain) => domain.route_id === route.id && !routes.some((r) => r.host_match.hostname === domain.hostname),
      )
      return [{ route, domain: own }, ...aliases.map((domain) => ({ route, domain, alias: true }))]
    })
}

/** Whether another route answers at the hostname: it lives on the same domain binding, which then has to stay. */
const sharedName = (routes: TunnelRoute[] | undefined, route: TunnelRoute, hostname: string | undefined) =>
  Boolean(hostname && routes?.some((other) => other.id !== route.id && other.host_match.hostname === hostname))

/** How many header, path and redirect rules the route carries. */
function ruleCount(route: TunnelRoute) {
  const rules = route.rewrite_rules
  if (!rules) return 0
  return (
    (rules.request_headers?.length ?? 0) +
    (rules.response_headers?.length ?? 0) +
    (rules.path_rewrite ? 1 : 0) +
    (rules.redirects?.length ?? 0)
  )
}

/** A hostname's state: its workspace domain is verified already, so a certificate copy (none for TCP and UDP), then ready. */
export const domainStates: Record<TunnelDomain["state"], { label: string; tone: "ok" | "wait" | "bad" }> = {
  requested: { label: "Waiting for DNS", tone: "wait" },
  waiting_dns: { label: "Waiting for DNS", tone: "wait" },
  verified: { label: "Getting a certificate", tone: "wait" },
  issuing_tls: { label: "Getting a certificate", tone: "wait" },
  ready: { label: "Ready", tone: "ok" },
  conflict: { label: "Used by another tunnel", tone: "bad" },
  dns_error: { label: "DNS record is wrong", tone: "bad" },
  tls_error: { label: "Certificate failed", tone: "bad" },
  expired: { label: "Expired", tone: "bad" },
  quarantined: { label: "Blocked", tone: "bad" },
}

/** The hostname still works; only getting its next certificate failed. */
export function RenewalFailed({ domain }: { domain: TunnelDomain }) {
  const { failure, expires_at } = domain.certificate
  if (domain.state !== "ready" || !failure || !expires_at) return null
  return (
    <span className="flex min-w-0 items-center gap-1 text-xs text-destructive">
      <WarningCircleIcon weight="fill" className="size-3.5 shrink-0" />
      <span className="trim-cap">
        Renewal failed. Works until <Time iso={expires_at} />. {String(failure.message ?? "")}
      </span>
    </span>
  )
}

export const addHostname = (onClick?: () => void) => (
  <Button variant="outline" size="lg" onClick={onClick}>
    <PlusIcon data-icon="inline-start" />
    Add
  </Button>
)

export function TunnelHostnames({ tunnel }: { tunnel: Tunnel }) {
  const routes = useApiQuery(routesQuery(tunnel.id))
  const domains = useApiQuery(domainsQuery(tunnel.id))
  const [adding, setAdding] = useShellState("tunnels/tunnel-hostnames.tsx:adding", false)
  const rows = addressRows(routes.data ?? [], domains.data)
  const last = useCount("hostnames", routes.data && domains.data && rows.length, 1)
  // The address Paperboat gave the website, never a port's.
  const managed = isWebAddress(tunnel.stable_endpoint)
    ? hostOf(tunnel.stable_endpoint)
    : (rows.find(({ route }) => route.host_match.type === "managed_exact")?.route.host_match.hostname ?? "")

  return (
    <Section title="Public hostnames" action={addHostname(() => setAdding(true))}>
      {/* A hostname of one's own is a row only once both are here. */}
      {routes.isPending || domains.isPending ? (
        <HostnamesLoading rows={last} />
      ) : routes.isError ? (
        <p className="border-b border-divider py-3 text-sm text-muted-foreground">
          Couldn’t load hostnames. <ErrorMessage error={routes.error} />
        </p>
      ) : rows.length === 0 ? (
        <p className="border-b border-divider py-3 text-sm text-muted-foreground">No hostnames yet.</p>
      ) : (
        rows.map((row) => (
          <HostnameRow key={row.alias ? row.domain!.id : row.route.id} {...row} tunnel={tunnel} managed={managed} />
        ))
      )}
      {adding && <RouteDialog tunnel={tunnel} managed={managed} onClose={() => setAdding(false)} />}
    </Section>
  )
}

export function HostnamesLoading({ rows }: { rows: number }) {
  return Array.from({ length: Math.max(1, rows) }, (_, index) => (
    <RouteLine
      key={index}
      address={<TextSkeleton line="" className="w-48" />}
      off={false}
      service={<TextSkeleton line="" className="w-32" />}
      actions={null}
    />
  ))
}

function HostnameRow({ route, domain, alias, tunnel, managed }: AddressRow & { tunnel: Tunnel; managed: string }) {
  // Another path at the same name keeps the binding.
  const shared = sharedName(useApiQuery(routesQuery(tunnel.id)).data, route, domain?.hostname)
  const queryClient = useQueryClient()
  const [editing, setEditing] = useState(false)
  const [ruling, setRuling] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const off = route.desired_state === "disabled"
  const host = alias && domain ? domain.hostname : routeHost(route)
  const refresh = async () => {
    await queryClient.invalidateQueries({ queryKey: tunnelKeys.routes(tunnel.id) })
    await queryClient.invalidateQueries({ queryKey: tunnelKeys.domains(tunnel.id) })
  }
  const toggle = useMutation({
    mutationFn: () => patchRoute(route, { desired_state: off ? "active" : "disabled" }),
    onSettled: refresh,
    onError: (error) => errorToast("Couldn’t change the hostname", error),
  })
  const state = domain && domainStates[domain.state]

  const entries: Entry[] = [
    ...(alias
      ? []
      : ([
          { kind: "item", label: "Edit", icon: PencilSimpleIcon, onSelect: () => setEditing(true) },
          ...(route.protocol === "http"
            ? ([
                { kind: "item", label: "Edit rules", icon: SlidersHorizontalIcon, onSelect: () => setRuling(true) },
              ] satisfies Entry[])
            : []),
          { kind: "item", label: off ? "Turn on" : "Turn off", icon: PowerIcon, onSelect: () => toggle.mutate() },
          { kind: "separator" },
        ] satisfies Entry[])),
    { kind: "item", label: "Remove hostname", icon: TrashIcon, destructive: true, onSelect: () => setDeleting(true) },
  ]

  return (
    <RowMenus
      label={`Actions for ${host}${route.path_prefix ?? ""}`}
      entries={entries}
      row={(actions) => (
        <RouteLine
          address={
            <>
              {host}
              {route.path_prefix && <span className="text-muted-foreground">{route.path_prefix}</span>}
            </>
          }
          off={off}
          badge={ruleCount(route) === 1 ? "1 rule" : ruleCount(route) > 1 && `${ruleCount(route)} rules`}
          service={originLabel(route.origin)}
          actions={actions}
        >
          {/* Only what is wrong or not ready yet: a working hostname says nothing, as Paperboat's own beside it does. */}
          {domain && <BindingDns hostname={domain.hostname} />}
          {state && state.tone !== "ok" && (
            <span
              className={cn(
                "flex shrink-0 items-center gap-1 text-xs",
                state.tone === "bad" ? "text-destructive" : "text-muted-foreground",
              )}
            >
              {state.tone === "bad" ? <WarningCircleIcon weight="fill" className="size-3.5" /> : null}
              <span className="trim-cap">{state.label}</span>
            </span>
          )}
          {domain && <RenewalFailed domain={domain} />}
        </RouteLine>
      )}
      dialogs={
        <>
          {editing && (
            <RouteDialog
              tunnel={tunnel}
              managed={managed}
              route={route}
              domain={domain}
              onClose={() => setEditing(false)}
            />
          )}
          {ruling && <RouteRulesDialog tunnel={tunnel} route={route} onClose={() => setRuling(false)} />}
          <ConfirmAction
            open={deleting}
            onOpenChange={setDeleting}
            title={`Remove ${host}${route.path_prefix ?? ""}?`}
            description={
              domain && !shared
                ? "This hostname stops reaching the tunnel. The name stays free to use again under its domain."
                : `This route stops sending traffic to ${originLabel(route.origin)}.`
            }
            action="Remove hostname"
            pending="Removing…"
            mutation={{
              mutationFn: () =>
                alias && domain ? removeDomain(domain) : deleteRoute(route, Boolean(domain && !shared)),
              onSettled: refresh,
            }}
          />
        </>
      }
    />
  )
}

/** One line of what a tunnel publishes: the address, what it leads to, what is wrong with it, and its menu. */
export function RouteLine({
  address,
  off,
  badge,
  phoneBadge,
  service,
  actions,
  children,
}: {
  address: ReactNode
  off: boolean
  badge?: ReactNode
  /** What only the service says, for a phone, which has no room for that. */
  phoneBadge?: string
  service: ReactNode
  actions: ReactNode
  children?: ReactNode
}) {
  const muted = "font-normal text-muted-foreground trim-cap"
  return (
    // A fixed grid, so the arrows and services line up down the list whatever the addresses.
    <div className="border-b border-divider py-2 text-sm data-popup-open:bg-surface">
      <div className="grid min-h-8 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-4 gap-y-1 sm:grid-cols-[minmax(0,1fr)_1rem_minmax(0,1fr)_10rem]">
        <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1.5">
          <WithDot
            dot={off && <HoverTip label="Off" content={<StatusDot online={false} />} />}
            className="font-mono text-code"
          >
            <span className={cn("truncate-x min-w-0 font-mono text-code trim-cap", off && "text-muted-foreground")}>
              {address}
            </span>
          </WithDot>
          {phoneBadge && (
            <Badge variant="outline" className={cn(muted, "sm:hidden")}>
              {phoneBadge}
            </Badge>
          )}
          {badge && (
            <Badge variant="outline" className={muted}>
              {badge}
            </Badge>
          )}
        </span>
        <ArrowRightIcon aria-hidden className="hidden size-3.5 justify-self-center text-muted-foreground sm:block" />
        <span className="hidden truncate-x min-w-0 font-mono text-code text-muted-foreground trim-cap sm:block">
          {service}
        </span>
        {/* On a phone what is wrong goes below the address, which needs the width. */}
        <span className="contents sm:flex sm:items-center sm:justify-end sm:gap-3">
          <span className="flex items-center gap-3 empty:hidden max-sm:order-last max-sm:col-span-2">{children}</span>
          {actions}
        </span>
      </div>
    </div>
  )
}

/**
 * Reads what people type for a service: `3000`, `localhost:3000`, or for a web app a URL such as
 * `https://localhost:8443` or `unix:/run/app.sock`. For a `published` app or device it is one of its ports.
 */
export function parseService(
  value: string,
  service: Service = "web",
  published?: { id: string; name?: string },
): Pick<RouteInput["origin"], "scheme" | "address" | "service"> | undefined {
  const text = value.trim()
  const unix = service === "web" && !published && /^unix:(\/.+)$/.exec(text)
  if (unix) return { scheme: "unix", address: unix[1] }
  const url = (service === "web" ? /^(https?|h2c):\/\/([^/\s]+)\/?$/ : /^(tcp|udp):\/\/([^/\s]+)\/?$/).exec(text)
  const typed = url?.[1] as RouteInput["origin"]["scheme"] | undefined
  const address = url?.[2] ?? text
  const here = published?.name && address.startsWith(`${published.name}:`) ? published.name : "localhost"
  const port = Number(
    (address.startsWith(`${here}:`) ? address.slice(here.length + 1) : address).match(/^\d{1,5}$/)?.[0],
  )
  const usual = service === "web" ? (port ? webScheme(port) : "http") : service === "both" ? "tcp" : service
  if (typed && service !== "web" && typed !== usual) return
  const scheme = typed ?? usual
  if (port) {
    if (port > 65535) return
    return published
      ? { scheme, address: "", service: { id: published.id, port } }
      : { scheme, address: `localhost:${port}` }
  }
  if (published || !/^[a-z0-9.-]+:\d{1,5}$|^\[[0-9a-f:]+\]:\d{1,5}$/i.test(address)) return
  return { scheme, address }
}

/** What a web app speaks; its port does not always say it. */
const webSchemes = [
  { value: "http", label: "HTTP" },
  { value: "https", label: "HTTPS" },
  { value: "h2c", label: "H2C" },
]

const machineAddress = (address: string) => address.replace(/^127\.0\.0\.1(?=:)/, "localhost")

/** A route's target as it is typed: the scheme only where the port does not say it. */
function serviceText({ scheme, address, service }: TunnelRoute["origin"]) {
  if (scheme === "unix") return `unix:${address}`
  if (scheme === "tcp" || scheme === "udp") return service ? String(service.port) : `${scheme}://${address}`
  const text = service ? String(service.port) : machineAddress(address)
  if (parseService(text)?.scheme === scheme) return text
  return `${scheme}://${service?.name ? `${service.name}:` : ""}${text}`
}

const sameTarget = (a: TunnelRoute["origin"], b: Pick<RouteInput["origin"], "scheme" | "address" | "service">) =>
  a.scheme === b.scheme &&
  (a.service || b.service
    ? a.service?.id === b.service?.id && a.service?.port === b.service?.port
    : machineAddress(a.address) === machineAddress(b.address))

/**
 * Add or edit a route. A public hostname: which hostname (the tunnel's own address, or your domain,
 * wildcards included) and optional path go to which service: on the machine, or an app or device published on it. Or a TCP or UDP port, which is only a
 * service: its address is its region's, and a private one is opened with pb and has none.
 */
export function RouteDialog({
  tunnel,
  managed,
  route,
  udp,
  domain: binding,
  onClose,
}: {
  tunnel: Tunnel
  managed: string
  route?: TunnelRoute
  /** The UDP route at the same address: it goes where the TCP one goes. */
  udp?: TunnelRoute
  domain?: TunnelDomain
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const [wantsWeb, setWeb] = useShellState("tunnels/tunnel-hostnames.tsx:web", !route || route.protocol === "http")
  const [protocol, setProtocol] = useShellState<Service | undefined>(
    "tunnels/tunnel-hostnames.tsx:protocol",
    udp ? "both" : route?.origin.scheme === "udp" || route?.origin.scheme === "tcp" ? route.origin.scheme : undefined,
  )
  const workspace = useWorkspace()?.id ?? ""
  const paperboats = useOurDomain()
  const ours = managed ? managed.slice(managed.indexOf(".") + 1) : paperboats
  const ownDomains = usableDomains(
    useApiQuery({ ...workspaceDomainsQuery(workspace), enabled: Boolean(workspace) }).data,
  )
  // Each is what the route has, or what a new one starts with, until it is changed here.
  const [typedAddress, setAddress] = useShellState<Address | undefined>(
    "tunnels/tunnel-hostnames.tsx:address",
    undefined,
  )
  const address =
    typedAddress ??
    (route?.protocol !== "http"
      ? { name: "", domain: ownDomains[0] ?? "" }
      : route.host_match.type === "managed_exact"
        ? { name: routeHost(route).split(".")[0], domain: "" }
        : splitHostname(routeHost(route), ownDomains))
  const [path, setPath] = useShellState("tunnels/tunnel-hostnames.tsx:path", route?.path_prefix ?? "")
  const [withPath, setWithPath] = useShellState("tunnels/tunnel-hostnames.tsx:with-path", Boolean(route?.path_prefix))
  const [typedService, setService] = useShellState<string | undefined>(
    "tunnels/tunnel-hostnames.tsx:service",
    undefined,
  )
  const [chosenTarget, setTarget] = useShellState<string | undefined>("tunnels/tunnel-hostnames.tsx:target", undefined)

  const ports = tunnel.access_mode === "public" // anyone reaches a TCP or UDP address
  const web = route ? route.protocol === "http" : wantsWeb || !ports
  const routes = useApiQuery(routesQuery(tunnel.id)).data
  // A new hostname starts with what the tunnel leads to already.
  const present =
    route ??
    (web ? routes?.filter((each) => each.protocol === "http").sort((a, b) => a.priority - b.priority)[0] : undefined)
  // "" is the tunnel's machine; else a published service of it, by id.
  const target = chosenTarget ?? present?.origin.service?.id ?? ""
  const typed =
    typedService ??
    (udp && !udp.origin.service ? udp.origin.address : present?.origin ? serviceText(present.origin) : "")
  const machine = useMachine(tunnel.created_by_host_id).data
  const published = useApiQuery({
    ...allServicesQuery(workspace, tunnel.created_by_host_id, ""),
    enabled: Boolean(workspace),
  }).data?.items.filter(canForwardTo)
  const leadsTo = present?.origin.service
  const picked = published?.find((each) => each.id === target)
  // A scheme chosen for a web app means nothing to its plain port.
  const service = !web && picked?.port ? String(picked.port) : typed
  const targetName = picked?.name ?? ((leadsTo?.id === target && leadsTo.name) || "No longer published")
  const unreachable = route?.protocol === "tcp_private" // made with pb and opened with it
  const kind: Service = web
    ? "web"
    : unreachable || picked?.kind === "host_port" // an app on a device is one TCP port
      ? "tcp"
      : (protocol ?? likelyProtocol(Number(service.trim().split(":").pop())))
  const appPort = picked?.port
  const asksProtocol = !web && !route && picked?.kind !== "host_port"
  // Both routes of a tunnel's ports enter in one region: only the first ones choose it.
  const hasPorts = routes?.some(publicPort)
  const domains = useApiQuery(domainsQuery(tunnel.id)).data
  const region = useRegion("route", !web && !route && !hasPorts)
  const origin = parseService(service, kind, target ? { id: target, name: targetName } : undefined)
  const portNumber = origin?.service?.port ?? Number(origin?.address.split(":").pop())
  const pathValue = web && path.trim() ? (path.trim().startsWith("/") ? path.trim() : `/${path.trim()}`) : null
  const global = web && !address.domain && Boolean(ours)
  const own = web && !global
  // The route at the tunnel's own address stays there; another one shares that address only with a path of its own.
  const stays = Boolean(managed && route?.host_match.type === "managed_exact" && routeHost(route) === managed)
  const atOwn = global && Boolean(managed) && (stays || (!address.name && Boolean(pathValue)))
  const host = atOwn ? managed : hostnameOf({ ...address, domain: address.domain || (ours ?? "") })
  const domain = own ? host : ""
  const held = Boolean(routes?.some((other) => routeHost(other) === host)) || host === managed
  // A second path of a name the tunnel already holds is served by the binding it has: another one is a conflict.
  const bound = Boolean(domains?.some((other) => other.hostname === domain))
  const wanted = useDebounced(address.name, 400)
  const asks = global && !atOwn && !held && !nameProblem(wanted)
  const answer = useApiQuery({ ...subdomainAvailabilityQuery(tunnel.id, wanted), enabled: asks }).data
  const available = asks && wanted === address.name ? answer : undefined
  const answered = routes?.some(
    (other) =>
      other.id !== route?.id &&
      !isPortRoute(other) &&
      routeHost(other) === host &&
      (other.path_prefix ?? null) === pathValue,
  )
  const hostMatch: RouteInput["host_match"] = unreachable
    ? { type: "catch_all" }
    : !own
      ? { type: "managed_exact", ...(web && host !== managed && { hostname: host }) }
      : domain.startsWith("*.")
        ? { type: "one_label_wildcard", hostname: domain, wildcard_labels: 1 }
        : { type: "exact", hostname: domain }
  const problems = {
    domain: !web
      ? undefined
      : own && !ownNamePattern.test(address.name)
        ? "Enter a name, * for every name, or @ for the domain itself."
        : (global && !atOwn && nameProblem(address.name)) ||
          (answered
            ? `This tunnel already answers at ${host}${pathValue ?? ""}.`
            : available && !available.available
              ? (available.message ?? "Someone else uses this name.")
              : undefined),
    service:
      service.trim() && !origin
        ? web
          ? target
            ? "Use a port, or https:// and a port."
            : "Use a port, or localhost:8443."
          : "Use a port."
        : undefined,
  }
  const full = useFullPlan(kind) !== undefined && !unreachable && !route
  const ready = Boolean(origin) && !problems.domain && !full
  const addressWrong = Boolean(problems.domain && (address.name || atOwn))
  const chosen = `${target} ${service}`

  /** The origin to save. What a route has beyond its target stays with it, and a certificate trusted for a target counts here too. */
  const originFor = (sent: { acknowledge: boolean }): RouteInput["origin"] => {
    const like =
      route && sameTarget(route.origin, origin!) ? route : routes?.find((each) => sameTarget(each.origin, origin!))
    const tls = like?.origin.tls
    return {
      ...origin!,
      // A new hostname's app hears the name its visitor asked for.
      preserve_host: route ? route.origin.preserve_host : web,
      ...(route?.origin.host_override && { host_override: route.origin.host_override }),
      ...(tls && { tls: like === route ? tls : { ...tls, server_name: undefined } }),
      ...(sent.acknowledge && { acknowledge_abuse_risk: true as const }),
    }
  }

  const save = useMutation({
    mutationFn: async (sent: { chosen: string; acknowledge: boolean }) => {
      const input = (protocol: RouteInput["protocol"]): RouteInput => ({
        name:
          route?.name ??
          (web
            ? routeName(host === managed ? null : host, pathValue)
            : `${protocol === "udp" ? "udp" : "tcp"}-${portNumber}`),
        protocol,
        host_match: hostMatch,
        path_prefix: pathValue,
        ...(!web && region.chosen && { region: region.chosen }),
        origin: {
          ...originFor(sent),
          ...(!web && { scheme: protocol === "udp" ? "udp" : "tcp" }),
        },
      })
      // Your own hostname is bound to the tunnel; its domain's verification and certificate cover it.
      if (route) {
        // UDP first: it is the one the server may ask about or refuse, and then nothing has changed.
        if (udp) await patchRoute(udp, { origin: input("udp").origin })
        const { name, host_match, path_prefix, origin } = input(route.protocol)
        // A port's hostname, protocol and number stay as they are.
        await patchRoute(route, web ? { name, host_match, path_prefix, origin } : { origin })
        if (!web || (own && binding?.hostname === domain)) return
        if (binding && !sharedName(routes, route, binding.hostname)) await removeDomain(binding)
        if (own && !bound) await addDomain(tunnel.id, domain, route.id)
        return
      }
      const made: string[] = []
      try {
        for (const protocol of web
          ? (["http"] as const)
          : kind === "both"
            ? (["tcp", "udp"] as const)
            : [kind as "tcp" | "udp"]) {
          made.push(await createRoute(tunnel.id, input(protocol)))
          if (own && !bound) await addDomain(tunnel.id, domain, made.at(-1)!)
        }
      } catch (error) {
        // Not half of it: neither a route without its hostname, nor one of the two protocols.
        for (const id of made) await removeRouteById(tunnel.id, id).catch(() => {})
        throw error
      }
    },
    onSuccess: onClose,
    // Also after an error: one of the two protocols may have changed.
    onSettled: async () => {
      await queryClient.invalidateQueries({ queryKey: tunnelKeys.routes(tunnel.id) })
      await queryClient.invalidateQueries({ queryKey: tunnelKeys.domains(tunnel.id) })
    },
  })

  const confirming = needsConfirmation(save.error) && save.variables?.chosen === chosen

  return (
    <Dialog open onOpenChange={(next) => !next && !save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {route ? "Edit" : "Add a"} {web || (route && !isPortRoute(route)) ? "public hostname" : "port"}
          </DialogTitle>
        </DialogHeader>
        <form
          className="flex min-w-0 flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (ready) save.mutate({ chosen, acknowledge: confirming })
          }}
        >
          {!route && ports && <ServiceChoice value={kind} onChange={setWeb} port={portNumber} />}
          {web && (
            <Field className="min-w-0 gap-1.5" data-invalid={addressWrong}>
              <FieldLabel htmlFor="hostname-address">Address</FieldLabel>
              <AddressInput
                id="hostname-address"
                value={address}
                onChange={setAddress}
                ours={ours}
                fixed={stays ? managed.split(".")[0] : undefined}
                placeholder={global && withPath && managed ? managed.split(".")[0] : "app"}
                invalid={addressWrong}
                describedBy="hostname-address-note"
              />
              <p
                id="hostname-address-note"
                role="status"
                className={cn("text-xs text-muted-foreground", addressWrong && "text-destructive")}
              >
                {(addressWrong && problems.domain) ||
                  (own
                    ? "* is every name, @ the domain itself."
                    : atOwn
                      ? "The tunnel’s own address."
                      : asks && address.name
                        ? available
                          ? "Available."
                          : "Checking…"
                        : withPath && managed
                          ? "Leave it empty for the tunnel’s own address."
                          : nameRules)}
              </p>
            </Field>
          )}
          <RegionChoice region={region} />
          {web && !withPath && (
            <TextButton
              onClick={() => setWithPath(true)}
              className="-mt-2 self-start text-xs text-muted-foreground underline-offset-4 hover:text-foreground"
            >
              Add a path
            </TextButton>
          )}
          {web && withPath && (
            <Field className="gap-1.5">
              <FieldName htmlFor="hostname-path" optional>
                Path
              </FieldName>
              <Input
                id="hostname-path"
                autoFocus={!route}
                placeholder="/api"
                value={path}
                onChange={(event) => setPath(event.target.value.replace(/\s/g, ""))}
                className="font-mono"
                autoComplete="off"
                spellCheck={false}
              />
            </Field>
          )}
          <div
            className={cn(
              "grid gap-3",
              web && appPort
                ? "grid-cols-[minmax(0,1fr)_5rem_6rem]"
                : asksProtocol
                  ? "grid-cols-[minmax(0,1fr)_minmax(0,1fr)_5rem]"
                  : "grid-cols-2",
            )}
          >
            <Field className="min-w-0 gap-1.5">
              <FieldLabel>Forwards to</FieldLabel>
              <MachineChoice
                value={machine}
                only={machine ?? null}
                service={target ? { id: target, name: targetName } : undefined}
                services={published ?? []}
                usable={() => true}
                onChange={(_, next) => {
                  setTarget(next?.id ?? "")
                  setService(String(next?.port ?? onlyPort(next?.ports) ?? ""))
                }}
              />
            </Field>
            <Field data-invalid={Boolean(problems.service)} className="min-w-0 gap-1.5">
              <FieldLabel htmlFor="hostname-service">Port</FieldLabel>
              {/* An app is one port; a machine or device has many. */}
              {picked?.port ? (
                <FixedField>{picked.port}</FixedField>
              ) : (
                <Input
                  id="hostname-service"
                  autoFocus={Boolean(route) || !web}
                  placeholder={target ? examplePorts[kind] : `localhost:${examplePorts[kind]}`}
                  value={service}
                  onChange={(event) => setService(event.target.value)}
                  aria-invalid={Boolean(problems.service)}
                  className="font-mono"
                  autoComplete="off"
                  spellCheck={false}
                />
              )}
              {problems.service && <FieldError>{problems.service}</FieldError>}
            </Field>
            {web && appPort && (
              <Field className="gap-1.5">
                <FieldLabel>Protocol</FieldLabel>
                <Choice
                  field
                  name="hostname-scheme"
                  title="Protocol"
                  value={origin?.scheme ?? webScheme(appPort)}
                  options={webSchemes}
                  onChange={(next) =>
                    setService(next === webScheme(appPort) ? String(appPort) : `${next}://${appPort}`)
                  }
                />
              </Field>
            )}
            {asksProtocol && <ProtocolChoice value={kind} onChange={setProtocol} />}
          </div>
          {save.isError &&
            (isLimitReached(save.error) ? (
              <LimitReached error={save.error} />
            ) : (
              <p className="text-sm text-destructive">
                {needsConfirmation(save.error) ? save.error.message : <ErrorMessage error={save.error} />}
                <DomainsLink error={save.error} onClick={onClose} />
              </p>
            ))}
          <DialogFooter>
            {full ? (
              <MorePorts />
            ) : (
              <>
                <Button type="button" variant="outline" size="lg" onClick={onClose} disabled={save.isPending}>
                  Cancel
                </Button>
                <Button type="submit" size="lg" disabled={!ready || save.isPending}>
                  {save.isPending
                    ? "Saving…"
                    : confirming
                      ? "Share anyway"
                      : route
                        ? "Save"
                        : web
                          ? "Add hostname"
                          : "Add port"}
                </Button>
              </>
            )}
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
