"use client"

import { useQuery } from "@tanstack/react-query"
import { clientConfigQuery, meQuery, useApiQuery, useMachines, useWorkspace, type Machine } from "@/lib/api"
import { newSubdomainQuery, wellFormedSubdomain } from "@/lib/tunnels"
import { useSettled } from "@/lib/use-settled"
import { usableDomains, workspaceDomainsQuery } from "@/lib/workspace-domains"
import { Choice } from "@/components/choice"
import { FixedField } from "@/components/crumb-picker"
import { AddressInput, hostnameOf, type Address } from "@/components/domains/hostname-input"
import { AudienceChoice, audienceOf, modeOf, portAudiences, useBrowserGated, type Audience } from "@/components/tunnels/free-browser-gate"
import { canPreview, MachineChoice, usePort } from "@/components/tunnels/machine-choice"
import { examplePorts, likelyProtocol, ProtocolChoice, RegionChoice, ServiceChoice, useFullPlan, useRegion, type Service } from "@/components/tunnels/port-service"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { useShellState } from "@/lib/use-shell-state"
import { cn } from "@/lib/utils"

/*
 * What New tunnel asks: what to share, from where, who can open it, at which address, and for how long. Only the port
 * has to be typed. What is typed as the address names the tunnel too; without it, its machine and port do. On your own machines it becomes a tunnel resource, with an expiry when it has a time limit; a
 * machine somebody shares with you cannot sign one, so a web app on it becomes a preview, the server's temporary kind.
 */

/** How long it lasts, in hours; "0" is no limit. */
const lifetimes = [
  { value: "0", label: "Until I delete it" },
  { value: "1", label: "1 hour" },
  { value: "8", label: "8 hours" },
  { value: "24", label: "24 hours" },
]
/** Under a new link's generated address, when it also gets one on your domain. */
export const alsoAt = (hostname: string) => `Also at ${hostname} once it is set up.`

/** A new tunnel's name: its domain, or its machine and port ("homelab-3000"). Short enough for the "-2" of a second one. */
export const madeUpName = (machine: string, port: number, hostname?: string) => {
  const word = (hostname ?? machine).toLowerCase().replace(/[^a-z0-9.-]+/g, "-").replace(/^[.-]+/, "")
  return hostname ? word.slice(0, 60) : `${word.slice(0, 50).replace(/[.-]+$/, "") || "tunnel"}-${port}`
}

export function useLinkSettings(machine?: Machine) {
  const workspace = useWorkspace()
  const machines = useMachines(true)
  const me = useApiQuery(meQuery).data
  const [chosen, setMachine] = useShellState<Machine | undefined>("tunnels/new-tunnel.tsx:chosen", machine)
  const port = usePort()
  const [web, setWeb] = useShellState("tunnels/new-tunnel.tsx:web", true)
  const [protocol, setProtocol] = useShellState<Service | undefined>("tunnels/new-tunnel.tsx:protocol", undefined)
  const service = web ? "web" : (protocol ?? likelyProtocol(port.value))
  const [wantedHours, setHours] = useShellState("tunnels/new-tunnel.tsx:hours", 0)
  const [chosenAccess, setAccess] = useShellState<Audience | undefined>("tunnels/new-tunnel.tsx:access", undefined)
  const [address, setAddress] = useShellState<Address>("tunnels/new-tunnel.tsx:address", { name: "", domain: "" })
  // Set by pressing Create with something missing: from then on the fields say what.
  const [tried, setTried] = useShellState("tunnels/new-tunnel.tsx:tried", false)

  // The machine signs a tunnel in its owner's name, so only they can have it create one.
  const mine = (candidate: Machine) => candidate.owner_account === me?.id
  const usable = (candidate: Machine) => canPreview(candidate) && (mine(candidate) || service === "web")
  const target =
    chosen ?? machines.data?.find((each) => canPreview(each) && mine(each)) ?? machines.data?.find(usable)
  const kind = !target || !me || mine(target) ? ("tunnel" as const) : ("preview" as const)
  const defaultAccess = workspace?.default_access[`${kind}s`] ?? "private"
  const gated = useBrowserGated()
  const audience = chosenAccess ?? audienceOf(defaultAccess, gated)
  // Nobody signs in to a UDP service; TCP is open to anyone, or private to its owner.
  const access = service === "udp" || service === "both" ? "public" : service === "tcp" && audience === "team" ? "private" : modeOf(audience)
  /** Opened with pb, at no address. */
  const unreachable = service === "tcp" && access === "private"
  const ours = useOurDomain(service)
  const region = useRegion("new", service !== "web" && access === "public" && !ours)
  const checked = useAddress(address, { service, ours, fixed: kind === "preview", off: unreachable })
  const problem = machines.data && me ? machineProblem(machines.data, target, service, mine) : undefined
  const portProblem = port.value ? undefined : port.text ? "Use 1 to 65535" : "Enter a port"
  const full = useFullPlan(service) !== undefined && access === "public"
  return {
    kind,
    mine,
    usable,
    target,
    setMachine,
    port,
    /** Shown once Create was pressed; a wrong port also while it is typed. */
    portProblem: tried || port.text ? portProblem : undefined,
    service,
    setWeb: (next: boolean) => {
      setTried(false)
      setWeb(next)
    },
    setProtocol,
    /** 0 for no time limit. */
    hours: kind === "preview" && !wantedHours ? 1 : wantedHours,
    setHours,
    access,
    audience,
    gated,
    setAccess,
    team: defaultAccess === "team",
    unreachable,
    ours,
    region,
    /** The plan has no room for a public address. */
    full,
    /** Where the service answers already, for its owner's machines and phone: no tunnel, no plan. */
    privateAddress:
      full && target && usable(target) && target.assigned_ip && privatePort(port.value)
        ? `${target.assigned_ip}:${port.value || ""}`
        : undefined,
    address,
    setAddress,
    ...checked,
    setTried,
    /** Why nothing can be created on the machine. */
    problem,
    /** Creating is off only while the reason is on screen, or nothing is known yet. */
    off: !workspace || !target || !usable(target) || full,
    complete: !portProblem && !checked.addressProblem,
  }
}

/** The ports private access covers by itself (shared/policy DefaultPrivatePorts); none typed yet counts as one of them. */
const privatePort = (port: number) => !port || port === 80 || port === 443 || port >= 1024

const protocolOf = (service: Service) => (service === "web" ? "http" : service === "udp" ? "udp" : "tcp")

/** What the server puts a new tunnel's name under; none for a workspace on its own edges, which serve only its own domains. */
function useOurDomain(service: Service) {
  const workspace = useWorkspace()?.id ?? ""
  const answer = useQuery({ ...newSubdomainQuery(workspace, "", protocolOf(service)), enabled: Boolean(workspace) }).data
  const usual = useApiQuery(clientConfigQuery).data?.tunnel_base_domain
  return answer ? answer.domain : usual
}

const nameRules = "Use 3 to 63 lowercase letters, numbers and dashes."

/**
 * What the typed address means: `subdomain` under Paperboat's domain or `hostname` on your own (neither for a random one
 * on Paperboat's), with the line that says whether it can be had.
 */
function useAddress(
  { name, domain }: Address,
  { service, ours, fixed, off }: { service: Service; ours?: string; fixed: boolean; off: boolean },
) {
  const workspace = useWorkspace()?.id ?? ""
  const domains = useApiQuery({ ...workspaceDomainsQuery(workspace), enabled: Boolean(workspace) }).data
  const own = domain || (ours ? "" : (usableDomains(domains)[0] ?? ""))
  const subdomain = !off && !own && !fixed ? name : ""
  const settled = useSettled(subdomain)
  const wellFormed = wellFormedSubdomain(subdomain)
  const check = useQuery({
    ...newSubdomainQuery(workspace, settled, protocolOf(service)),
    enabled: Boolean(workspace) && settled === subdomain && wellFormed,
  })
  const [random] = useShellState("tunnels/new-tunnel.tsx:random", randomName)
  if (off) return {}
  if (own) {
    const problem = !name || /^(@|[a-z0-9]([a-z0-9-]*[a-z0-9])?)$/.test(name) ? undefined : "Use letters, numbers and dashes."
    const hostname = hostnameOf({ name: name || random, domain: own })
    const taken = domains?.some((each) =>
      each.used_by.some((use) => use.hostname === hostname && use.certificate_state !== "not_applicable"),
    )
    return { hostname, addressProblem: problem, addressNote: taken && !problem ? `Another tunnel uses ${hostname}.` : name ? (service === "web" ? "HTTPS is included." : "The port is added.") : undefined }
  }
  if (!ours && domains) return { addressProblem: "Your own edges need a domain of yours. Add one first." }
  if (fixed) return { addressNote: "On your own machines you can choose the name." }
  if (!subdomain) return {}
  if (!wellFormed) return { addressProblem: nameRules }
  const answer = settled === subdomain ? check.data : undefined
  return {
    subdomain,
    addressProblem: answer && !answer.available ? answer.message : undefined,
    addressNote: answer?.available ? "Available." : check.isError ? undefined : "Checking…",
  }
}

/** Eight letters and digits, as unguessable as a random address on Paperboat's domain needs to be on yours. */
const randomName = () =>
  Array.from(crypto.getRandomValues(new Uint8Array(8)), (byte) => "abcdefghijkmnpqrstuvwxyz23456789"[byte % 32]).join("")

function machineProblem(
  machines: Machine[],
  target: Machine | undefined,
  service: Service,
  mine: (machine: Machine) => boolean,
) {
  if (!target)
    return machines.length
      ? "None of your machines can do this right now. Bring one online first."
      : "Add a machine first. The address leads to it."
  if (!target.online) return `${target.alias} is offline. Bring it online or choose another machine.`
  if (!canPreview(target)) return `Tunnels are off on ${target.alias}.`
  if (service !== "web" && !mine(target)) return `${target.alias} isn’t yours: only a web app can be shared from it.`
}

export function LinkSettings({ settings }: { settings: ReturnType<typeof useLinkSettings> }) {
  const { kind, port, portProblem, service, access } = settings
  return (
    <>
      <ServiceChoice
        value={service}
        onChange={settings.setWeb}
        port={port.value}
        open={service !== "web" && access === "public"}
        privately={privatePort(port.value) ? "Private use is free." : "Private use starts at port 1024."}
      />
      <div className="flex flex-col gap-1.5">
        <div className={cn("grid gap-3", service === "web" ? "grid-cols-[minmax(0,1fr)_6rem]" : "grid-cols-[minmax(0,1fr)_5rem_6rem]")}>
          <Field className="min-w-0 gap-1.5">
            <FieldLabel>Machine</FieldLabel>
            <MachineChoice
              value={settings.target}
              onChange={settings.setMachine}
              usable={settings.usable}
              why={(machine) => (settings.mine(machine) || service === "web" ? undefined : "Not yours")}
            />
          </Field>
          {service !== "web" && <ProtocolChoice value={service} onChange={settings.setProtocol} />}
          <Field className="gap-1.5" data-invalid={Boolean(portProblem)}>
            <FieldLabel htmlFor="tunnel-port">Port</FieldLabel>
            <Input
              id="tunnel-port"
              autoFocus
              inputMode="numeric"
              autoComplete="off"
              placeholder={examplePorts[service]}
              value={port.text}
              onChange={(event) => port.set(event.target.value)}
              aria-invalid={Boolean(portProblem)}
              className="font-mono"
            />
            {portProblem && <FieldError>{portProblem}</FieldError>}
          </Field>
        </div>
        {settings.problem && <p className="text-xs text-muted-foreground">{settings.problem}</p>}
      </div>
      <Field className="gap-1.5">
        <FieldLabel>Who can open it</FieldLabel>
        {service === "web" ? (
          <AudienceChoice
            field
            name="new-tunnel"
            value={settings.audience}
            gated={settings.gated}
            onChange={settings.setAccess}
            team={settings.team}
          />
        ) : (
          <Choice
            field
            name="new-tunnel-port"
            title="Who can open it"
            value={access}
            options={(["public", "private"] as const).map((mode) => ({
              value: mode,
              ...portAudiences[mode],
              ...(mode === "private" && service !== "tcp" && { disabled: true, detail: "With TCP alone: UDP is open to anyone." }),
            }))}
            onChange={(next) => settings.setAccess(next === "public" ? "anyone" : "me")}
          />
        )}
      </Field>
      <Field className="min-w-0 gap-1.5" data-invalid={Boolean(settings.addressProblem)}>
        <FieldLabel htmlFor="tunnel-address">Address</FieldLabel>
        {settings.unreachable ? (
          <FixedField>None, opened with pb</FixedField>
        ) : (
          <AddressInput
            id="tunnel-address"
            value={settings.address}
            onChange={settings.setAddress}
            ours={settings.ours}
            fixed={kind === "preview" ? "" : undefined}
            invalid={Boolean(settings.addressProblem)}
            describedBy="tunnel-address-note"
          />
        )}
        {/* Always one line, so nothing below it moves. */}
        <p
          id="tunnel-address-note"
          role="status"
          className={cn("text-xs text-muted-foreground", settings.addressProblem && "text-destructive")}
        >
          {settings.addressProblem ??
            settings.addressNote ??
            (settings.unreachable
              ? `Open it with pb access tunnel ${madeUpName(settings.target?.alias ?? "", port.value || Number(examplePorts.tcp))}`
              : service === "web"
                ? "Leave it empty for a random name."
                : "Leave it empty for a random name. The port is added.")}
        </p>
      </Field>
      <div className="flex flex-col gap-1.5">
        <div className={cn("grid gap-3", settings.region.regions.length > 0 && "grid-cols-2")}>
          <Field className="min-w-0 gap-1.5">
            <FieldLabel>Keep it running</FieldLabel>
            <Choice
              field
              name="tunnel-lifetime"
              title="Keep it running"
              value={String(settings.hours)}
              options={
                kind === "preview"
                  ? lifetimes.map((each) =>
                      each.value === "0" ? { ...each, disabled: true, detail: "On your own machines." } : each,
                    )
                  : lifetimes
              }
              onChange={(value) => settings.setHours(Number(value))}
            />
          </Field>
          <RegionChoice region={settings.region} />
        </div>
        <p className="text-xs text-muted-foreground">
          {settings.hours ? "Runs in the background, then ends by itself." : "Runs in the background, also after a restart."}
        </p>
      </div>
    </>
  )
}
