"use client"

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
import { useState } from "react"
import { useApiQuery } from "@/lib/api"
import {
  addDomain,
  createRoute,
  deleteRoute,
  domainsQuery,
  hostOf,
  originLabel,
  patchRoute,
  removeDomain,
  removeRouteById,
  routeName,
  routesQuery,
  tunnelKeys,
  type RouteInput,
  type Tunnel,
  type TunnelDomain,
  type TunnelRoute,
} from "@/lib/tunnels"
import { cn } from "@/lib/utils"
import {
  examplePorts,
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
import { FixedField } from "@/components/crumb-picker"
import { ConfirmAction } from "@/components/list-toolbar"
import { RowMenus, type Entry } from "@/components/row-menus"
import { BindingDns } from "@/components/domains/dns-records"
import { AddressInput, hostnameOf, splitHostname, type Address } from "@/components/domains/hostname-input"
import { Section } from "@/components/section"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { isLimitReached, LimitReached } from "@/components/limit-reached"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { RouteRulesDialog } from "@/components/tunnels/tunnel-route-rules"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/*
 * Cloudflare Tunnel's model: a tunnel has public hostnames, each sending one hostname (and
 * optionally a path) to one service on the machine. The server keeps that as two things, a route
 * (hostname → service) and, for your own domain, a domain binding that serves the hostname with
 * its workspace domain's certificate. Here they are one row: adding a hostname creates both,
 * removing it removes both. Hostnames come from the workspace's verified domains (Domains page).
 */

/** The hostname a route answers, as people write it. */
export function routeHost(route: TunnelRoute) {
  const match = route.host_match
  if (route.protocol === "tcp_private") return "Opened with pb"
  if (match.type === "catch_all") return "Any other hostname"
  if (match.type === "one_label_wildcard") return `*.${(match.hostname ?? "").replace(/^\*\./, "")}`
  return withPort(match.hostname ?? "", route)
}

/** A name a route is reached at: with its port, for a TCP or UDP one. */
const withPort = (hostname: string, route: TunnelRoute) => {
  const port = publicPort(route)
  if (port && !hostname) return `No address (port ${port})` // no region is left for it to enter through
  return `${hostname}${port ? `:${port}` : ""}`
}

/** What a service that takes both protocols at one port leads to. */
export const bothLabel = (route: TunnelRoute) => originLabel(route.origin).replace(/^tcp:\/\//, "TCP + UDP ")

/** One address of the tunnel: a hostname on a route. */
type AddressRow = {
  route: TunnelRoute
  domain?: TunnelDomain
  /** The row is one more hostname on the route: removing it removes only that hostname. */
  alias?: boolean
  /** The same address and service over UDP: the row is both, and what is done to it is done to both. */
  udp?: { route: TunnelRoute; domain?: TunnelDomain }
}

/** Every address once: TCP and UDP at one port that lead to one service are one row. */
export function addressRows(routes: TunnelRoute[], domains: TunnelDomain[] = []): AddressRow[] {
  const rows = [...routes]
    .sort((a, b) => a.priority - b.priority)
    .flatMap((route): AddressRow[] => {
      const bound = domains.filter((domain) => domain.route_id === route.id)
      const own = bound.find((domain) => domain.hostname === route.host_match.hostname)
      // Hostnames bound to this route besides its own match (pb tunnel create --domain adds them to the default route).
      return [{ route, domain: own }, ...bound.filter((domain) => domain !== own).map((domain) => ({ route, domain, alias: true }))]
    })
  const twin = (tcp: AddressRow, udp: AddressRow) =>
    tcp.route.protocol === "tcp" &&
    udp.route.protocol === "udp" &&
    addressOf(tcp) === addressOf(udp) &&
    Boolean(tcp.alias) === Boolean(udp.alias) &&
    tcp.route.origin.address === udp.route.origin.address &&
    tcp.route.desired_state === udp.route.desired_state
  return rows
    .filter((row) => !rows.some((tcp) => twin(tcp, row)))
    .map((row) => ({ ...row, udp: rows.find((udp) => twin(row, udp)) }))
}

const addressOf = ({ route, domain, alias }: AddressRow) =>
  alias && domain ? withPort(domain.hostname, route) : routeHost(route)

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

export function TunnelHostnames({ tunnel }: { tunnel: Tunnel }) {
  const routes = useApiQuery(routesQuery(tunnel.id))
  const domains = useApiQuery(domainsQuery(tunnel.id))
  const [adding, setAdding] = useShellState("tunnels/tunnel-hostnames.tsx:adding", false)
  // The address Paperboat gave the tunnel. Its own endpoint may name your domain instead, when it serves only ports.
  const managed =
    routes.data?.find((route) => route.host_match.type === "managed_exact")?.host_match.hostname ??
    hostOf(tunnel.stable_endpoint).replace(/:\d+$/, "")

  return (
    <Section
      title="Public hostnames"
      action={
        <Button variant="secondary" size="sm" onClick={() => setAdding(true)}>
          <PlusIcon data-icon="inline-start" />
          Add
        </Button>
      }
    >
      {routes.isPending ? (
        <div className="flex h-12 items-center border-b border-divider">
          <Skeleton className="h-4 w-1/3" />
        </div>
      ) : routes.isError ? (
        <p className="border-b border-divider py-3 text-sm text-muted-foreground">
          Couldn’t load hostnames. <ErrorMessage error={routes.error} />
        </p>
      ) : routes.data.length === 0 ? (
        <p className="border-b border-divider py-3 text-sm text-muted-foreground">No hostnames yet.</p>
      ) : (
        addressRows(routes.data, domains.data).map((row) => (
          <HostnameRow key={row.alias ? row.domain!.id : row.route.id} {...row} tunnel={tunnel} managed={managed} />
        ))
      )}
      {adding && <HostnameDialog tunnel={tunnel} managed={managed} onClose={() => setAdding(false)} />}
    </Section>
  )
}

function HostnameRow({
  route,
  domain,
  alias,
  udp,
  tunnel,
  managed,
}: AddressRow & { tunnel: Tunnel; managed: string }) {
  const queryClient = useQueryClient()
  const [editing, setEditing] = useState(false)
  const [ruling, setRuling] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const off = route.desired_state === "disabled"
  const host = addressOf({ route, domain, alias })
  // TCP and UDP can be apart at one address (one is off): then this is what tells the two rows from each other.
  const only = publicPort(route) && !udp ? route.protocol.toUpperCase() : undefined
  const refresh = async () => {
    await queryClient.invalidateQueries({ queryKey: tunnelKeys.routes(tunnel.id) })
    await queryClient.invalidateQueries({ queryKey: tunnelKeys.domains(tunnel.id) })
  }
  const toggle = useMutation({
    mutationFn: async () => {
      for (const each of udp ? [route, udp.route] : [route]) await patchRoute(each, { desired_state: off ? "active" : "disabled" })
    },
    // Also after an error: one of the two may have changed.
    onSettled: refresh,
    onError: (error) => errorToast("Couldn’t change the hostname", error),
  })
  const state = domain && domainStates[domain.state]

  const entries: Entry[] = [
    ...(alias
      ? []
      : ([
          { kind: "item", label: "Edit…", icon: PencilSimpleIcon, onSelect: () => setEditing(true) },
          ...(route.protocol === "http"
            ? ([
                { kind: "item", label: "Edit rules…", icon: SlidersHorizontalIcon, onSelect: () => setRuling(true) },
              ] satisfies Entry[])
            : []),
          { kind: "item", label: off ? "Turn on" : "Turn off", icon: PowerIcon, onSelect: () => toggle.mutate() },
          { kind: "separator" },
        ] satisfies Entry[])),
    { kind: "item", label: "Remove hostname", icon: TrashIcon, destructive: true, onSelect: () => setDeleting(true) },
  ]

  return (
    <RowMenus
      label={`Actions for ${host}${route.path_prefix ?? ""}${only ? ` (${only})` : ""}`}
      entries={entries}
      row={(actions) => (
        <div className="flex flex-col gap-1 border-b border-divider py-2 text-sm data-popup-open:bg-surface">
          {/* A fixed grid, so the arrows and services line up down the list whatever the hostnames. */}
          <div className="grid min-h-8 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-4 gap-y-1 sm:grid-cols-[minmax(0,1fr)_1rem_minmax(0,1fr)_10rem]">
            <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
              {/* Never cut: a port is at the end. */}
              <span className={`min-w-0 font-mono text-code trim-cap wrap-anywhere ${off ? "text-muted-foreground" : ""}`}>
                {host}
                {route.path_prefix && <span className="text-muted-foreground">{route.path_prefix}</span>}
              </span>
              {/* A phone has no room for the service, which says it on a wider screen. */}
              {only && (
                <Badge variant="outline" className="font-normal text-muted-foreground trim-cap sm:hidden">
                  {only}
                </Badge>
              )}
              {off && (
                <Badge variant="outline" className="font-normal text-muted-foreground trim-cap">
                  Off
                </Badge>
              )}
              {ruleCount(route) > 0 && (
                <Badge variant="outline" className="font-normal text-muted-foreground trim-cap">
                  {ruleCount(route) === 1 ? "1 rule" : `${ruleCount(route)} rules`}
                </Badge>
              )}
            </span>
            <ArrowRightIcon aria-hidden className="hidden size-3.5 justify-self-center text-muted-foreground sm:block" />
            <span className="hidden truncate-x min-w-0 font-mono text-code text-muted-foreground trim-cap sm:block">
              {udp ? bothLabel(route) : originLabel(route.origin)}
            </span>
            {/* On a phone the status goes below the hostname, which needs the width. */}
            <span className="contents sm:flex sm:items-center sm:justify-end sm:gap-3">
              <span className="flex items-center gap-3 empty:hidden max-sm:order-last max-sm:col-span-2">
                {/* Only what is wrong or not ready yet: a working hostname says nothing, whoever's domain it is on. */}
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
              </span>
              {actions}
            </span>
          </div>
        </div>
      )}
      dialogs={
        <>
          {editing && (
            <HostnameDialog tunnel={tunnel} managed={managed} route={route} udp={udp?.route} domain={domain} onClose={() => setEditing(false)} />
          )}
          {ruling && <RouteRulesDialog tunnel={tunnel} route={route} onClose={() => setRuling(false)} />}
          <ConfirmAction
            open={deleting}
            onOpenChange={setDeleting}
            title={`Remove ${host}${route.path_prefix ?? ""}?`}
            description={
              domain
                ? "This hostname stops reaching the tunnel. The name stays free to use again under its domain."
                : `This route stops sending traffic to ${udp ? bothLabel(route) : originLabel(route.origin)}.`
            }
            action="Remove hostname"
            pending="Removing…"
            mutation={{
              mutationFn: async () => {
                for (const each of udp ? [udp, { route, domain }] : [{ route, domain }]) {
                  if (each.domain) await removeDomain(each.domain)
                  if (!alias) await deleteRoute(each.route)
                }
              },
              onSettled: refresh,
            }}
          />
        </>
      }
    />
  )
}

/**
 * Reads what people type for a service: `3000`, `localhost:3000`, or for a web app a URL such as
 * `https://localhost:8443` or `unix:/run/app.sock`.
 */
export function parseService(value: string, service: Service = "web"): RouteInput["origin"] | undefined {
  const text = value.trim()
  const scheme = service === "web" ? "http" : service === "both" ? "tcp" : service
  if (/^\d{1,5}$/.test(text)) return { scheme, address: `localhost:${text}`, preserve_host: false }
  const unix = service === "web" && /^unix:(\/.+)$/.exec(text)
  if (unix) return { scheme: "unix", address: unix[1], preserve_host: false }
  const url = (service === "web" ? /^(https?|h2c):\/\/([^/\s]+)\/?$/ : /^(tcp|udp):\/\/([^/\s]+)\/?$/).exec(text)
  if (url && service !== "web" && url[1] !== scheme) return
  const [typed, address] = url ? [url[1], url[2]] : [scheme, text]
  if (!/^[a-z0-9.-]+:\d{1,5}$|^\[[0-9a-f:]+\]:\d{1,5}$/i.test(address)) return
  return { scheme: typed as RouteInput["origin"]["scheme"], address, preserve_host: false }
}

const serviceText = (origin: TunnelRoute["origin"]) =>
  origin.scheme === "unix"
    ? `unix:${origin.address}`
    : origin.scheme === "http"
      ? origin.address.replace(/^127\.0\.0\.1(?=:)/, "localhost")
      : `${origin.scheme}://${origin.address}`

/**
 * Add or edit a public hostname, Cloudflare-style: which hostname (the tunnel's own address, or
 * your domain, wildcards included) and optional path go to which service on the machine. A TCP or UDP service gets a
 * port of its own at that hostname; a private TCP one is opened with pb and has none.
 */
function HostnameDialog({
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
  const ours = managed.slice(managed.indexOf(".") + 1)
  const [address, setAddress] = useShellState<Address>(
    "tunnels/tunnel-hostnames.tsx:address",
    route?.protocol === "http" && route.host_match.type !== "managed_exact"
      ? splitHostname(routeHost(route), [])
      : { name: "", domain: "" },
  )
  const [path, setPath] = useShellState("tunnels/tunnel-hostnames.tsx:path", route?.path_prefix ?? "")
  const [service, setService] = useShellState(
    "tunnels/tunnel-hostnames.tsx:service",
    udp ? udp.origin.address : route ? serviceText(route.origin) : "",
  )

  const ports = tunnel.access_mode === "public" // anyone reaches a TCP or UDP address
  const web = route ? route.protocol === "http" : wantsWeb || !ports
  const unreachable = route?.protocol === "tcp_private" // made with pb and opened with it
  const kind: Service = web
    ? "web"
    : unreachable
      ? "tcp"
      : (protocol ?? likelyProtocol(Number(service.trim().split(":").pop())))
  const own = !unreachable && Boolean(address.domain || !managed)
  // Both routes of a tunnel's ports enter in one region: only the first ones choose it.
  const hasPorts = useApiQuery(routesQuery(tunnel.id)).data?.some(publicPort)
  const region = useRegion("route", !web && !unreachable && !route && !managed && !hasPorts)
  const origin = parseService(service, kind)
  const domain = own ? hostnameOf(address) : ""
  const pathValue = web && path.trim() ? (path.trim().startsWith("/") ? path.trim() : `/${path.trim()}`) : null
  const hostMatch: RouteInput["host_match"] = unreachable
    ? { type: "catch_all" }
    : !own || !web
      ? { type: "managed_exact" }
      : domain.startsWith("*.")
        ? { type: "one_label_wildcard", hostname: domain, wildcard_labels: 1 }
        : { type: "exact", hostname: domain }
  const problems = {
    domain:
      own && !(web ? /^(@|\*|[a-z0-9]([a-z0-9-]*[a-z0-9])?)$/ : /^(@|[a-z0-9]([a-z0-9-]*[a-z0-9])?)$/).test(address.name)
        ? web
          ? "Enter a name, * for every name, or @ for the domain itself."
          : "Enter a name, or @ for the domain itself."
        : undefined,
    service:
      service.trim() && !origin
        ? web
          ? "Use a port, host:port, or a URL like https://localhost:8443."
          : "Use a port, or host:port."
        : undefined,
  }
  const full = useFullPlan(kind) !== undefined && !unreachable && !route
  const ready = Boolean(origin) && !problems.domain && !full

  const save = useMutation({
    mutationFn: async (sent: { service: string; acknowledge: boolean }) => {
      const input = (protocol: RouteInput["protocol"]): RouteInput => ({
        name: route?.name ?? (web ? routeName(own ? domain : null, pathValue) : `${protocol === "udp" ? "udp" : "tcp"}-${origin!.address.split(":").pop()}`),
        protocol,
        host_match: hostMatch,
        path_prefix: pathValue,
        ...(!web && region.chosen && { region: region.chosen }),
        origin: {
          ...origin!,
          ...(!web && { scheme: protocol === "udp" ? "udp" : "tcp" }),
          ...(sent.acknowledge && { acknowledge_abuse_risk: true as const }),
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
        if (binding) await removeDomain(binding)
        if (own) await addDomain(tunnel.id, domain, route.id)
        return
      }
      const made: string[] = []
      try {
        for (const protocol of web ? (["http"] as const) : kind === "both" ? (["tcp", "udp"] as const) : [kind as "tcp" | "udp"]) {
          made.push(await createRoute(tunnel.id, input(protocol)))
          if (own) await addDomain(tunnel.id, domain, made.at(-1)!)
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

  const confirming = needsConfirmation(save.error) && save.variables?.service === service

  return (
    <Dialog open onOpenChange={(next) => !next && !save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{route ? "Edit public hostname" : "Add a public hostname"}</DialogTitle>
        </DialogHeader>
        <form
          className="flex min-w-0 flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (ready) save.mutate({ service, acknowledge: confirming })
          }}
        >
          {!route && ports && (
            <ServiceChoice
              value={kind}
              onChange={setWeb}
              port={Number(origin?.address.split(":").pop())}
            />
          )}
          <Field className="min-w-0 gap-1.5" data-invalid={Boolean(address.name && problems.domain)}>
            <FieldLabel htmlFor="hostname-address">Address</FieldLabel>
            {unreachable ? (
              <FixedField>None, opened with pb</FixedField>
            ) : route && !web ? (
              <FixedField>{routeHost(route)}</FixedField>
            ) : (
              <AddressInput
                id="hostname-address"
                value={address}
                onChange={setAddress}
                ours={managed ? ours : undefined}
                fixed={managed.slice(0, managed.indexOf("."))}
                placeholder="app"
                invalid={Boolean(address.name && problems.domain)}
                describedBy="hostname-address-note"
              />
            )}
            {!unreachable && (web || !route) && (
              <p
                id="hostname-address-note"
                className={cn("text-xs text-muted-foreground", address.name && problems.domain && "text-destructive")}
              >
                {(address.name && problems.domain) ||
                  (!own
                    ? web
                      ? "The tunnel’s own address."
                      : "The tunnel’s own address. The port is added."
                    : web
                      ? "* is every name, @ the domain itself."
                      : "The port is added.")}
              </p>
            )}
          </Field>
          <RegionChoice region={region} />
          {web && (
            <Field className="gap-1.5">
              <FieldLabel htmlFor="hostname-path" className="flex justify-between">
                Path
                <span className="font-normal text-muted-foreground">Optional</span>
              </FieldLabel>
              <Input
                id="hostname-path"
                placeholder="/api"
                value={path}
                onChange={(event) => setPath(event.target.value.replace(/\s/g, ""))}
                className="font-mono"
                autoComplete="off"
                spellCheck={false}
              />
            </Field>
          )}
          <div className={cn("grid gap-3", !web && !route && "grid-cols-[minmax(0,1fr)_5rem]")}>
          <Field data-invalid={Boolean(problems.service)} className="gap-1.5">
            <FieldLabel htmlFor="hostname-service">Service</FieldLabel>
            <Input
              id="hostname-service"
              autoFocus={!own}
              placeholder={`localhost:${examplePorts[kind]}`}
              value={service}
              onChange={(event) => setService(event.target.value)}
              aria-invalid={Boolean(problems.service)}
              className="font-mono"
              autoComplete="off"
              spellCheck={false}
            />
            {problems.service ? (
              <FieldError>{problems.service}</FieldError>
            ) : (
              <p className="text-xs text-muted-foreground">On the tunnel’s machine. A port works too.</p>
            )}
          </Field>
            {!web && !route && <ProtocolChoice value={kind} onChange={setProtocol} />}
          </div>
          {save.isError &&
            (isLimitReached(save.error) ? (
              <LimitReached error={save.error} />
            ) : (
              <p className="text-sm text-destructive">
                {needsConfirmation(save.error) ? save.error.message : <ErrorMessage error={save.error} />}
              </p>
            ))}
          <DialogFooter>
            {full ? (
              <MorePorts />
            ) : (
              <>
                <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={save.isPending}>
                  Cancel
                </Button>
                <Button type="submit" size="lg" disabled={!ready || save.isPending}>
                  {save.isPending ? "Saving…" : confirming ? "Share anyway" : route ? "Save" : "Add hostname"}
                </Button>
              </>
            )}
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
