"use client"

import { useQuery } from "@tanstack/react-query"
import { clientConfigQuery, meQuery, useApiQuery, useMachines, useWorkspace, type Machine } from "@/lib/api"
import { onlyPort } from "@/lib/service-commands"
import { allServicesQuery, type Service as PublishedService } from "@/lib/services"
import { newSubdomainQuery, wellFormedSubdomain } from "@/lib/tunnels"
import { useDebounced } from "@/hooks/use-debounced"
import { usableDomains, workspaceDomainsQuery, type WorkspaceDomain } from "@/lib/workspace-domains"
import { Choice } from "@/components/choice"
import { FixedField } from "@/components/crumb-picker"
import { AddressInput, hostnameOf, type Address } from "@/components/domains/hostname-input"
import {
  AudienceChoice,
  audienceOf,
  modeFor,
  useBrowserGated,
  type Audience,
} from "@/components/tunnels/free-browser-gate"
import { canTunnel, MachineChoice, PortInput, usePort } from "@/components/tunnels/machine-choice"
import {
  examplePorts,
  likelyProtocol,
  ProtocolChoice,
  RegionChoice,
  ServiceChoice,
  useFullPlan,
  useRegion,
  type Service,
} from "@/components/tunnels/port-service"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { useShellState } from "@/lib/use-shell-state"
import { cn } from "@/lib/utils"

/*
 * What New tunnel asks; only the port has to be typed. On your own machine it becomes a tunnel resource; a machine
 * shared with you cannot sign one, so a web app there gets a temporary tunnel. It forwards to the machine itself, or to
 * an app or device published on it.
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
  const word = (hostname ?? machine)
    .toLowerCase()
    .replace(/[^a-z0-9.-]+/g, "-")
    .replace(/^[.-]+/, "")
  return hostname ? word.slice(0, 60) : `${word.slice(0, 50).replace(/[.-]+$/, "") || "tunnel"}-${port}`
}

export function useLinkSettings(machine?: Machine, from?: PublishedService) {
  const workspace = useWorkspace()
  const machines = useMachines(true)
  const me = useApiQuery(meQuery).data
  const [chosen, setMachine] = useShellState<Machine | undefined>("tunnels/new-tunnel.tsx:chosen", machine)
  const [published, setPublished] = useShellState<PublishedService | undefined>(
    "tunnels/new-tunnel.tsx:published",
    from,
  )
  const services = useApiQuery({
    ...allServicesQuery(workspace?.id ?? "", undefined, ""),
    enabled: Boolean(workspace),
  }).data?.items
  const port = usePort(String(published?.port ?? onlyPort(published?.ports) ?? ""))
  const [web, setWeb] = useShellState("tunnels/new-tunnel.tsx:web", true)
  const [protocol, setProtocol] = useShellState<Service | undefined>("tunnels/new-tunnel.tsx:protocol", undefined)
  // An app on a device is one TCP port.
  const service = web ? "web" : published?.kind === "host_port" ? "tcp" : (protocol ?? likelyProtocol(port.value))
  const [wantedHours, setHours] = useShellState("tunnels/new-tunnel.tsx:hours", 0)
  const [chosenAccess, setAccess] = useShellState<Audience | undefined>("tunnels/new-tunnel.tsx:access", undefined)
  const [address, setAddress] = useShellState<Address>("tunnels/new-tunnel.tsx:address", { name: "", domain: "" })
  // Set by pressing Create with something missing: from then on the fields say what.
  const [tried, setTried] = useShellState("tunnels/new-tunnel.tsx:tried", false)

  // A personal machine signs a tunnel in its owner's name, so only they can have it create one. A team's makes it for
  // whoever may create tunnels there.
  const mine = (candidate: Machine) => Boolean(candidate.owner_team_id) || candidate.owner_account === me?.id
  const usable = (candidate: Machine) =>
    canTunnel(candidate) && !refused(candidate) && (mine(candidate) || service === "web")
  const target = chosen ?? machines.data?.find((each) => usable(each) && mine(each)) ?? machines.data?.find(usable)
  const temporary = Boolean(target && me && !mine(target))
  const defaultAccess = workspace?.default_access.tunnels ?? "private"
  const gated = useBrowserGated()
  const audience = chosenAccess ?? audienceOf(published ? "private" : defaultAccess, gated)
  // Nobody signs in to a TCP or UDP address. Private use needs no tunnel.
  const access = service === "web" ? modeFor[audience] : "public"
  const ours = useOurDomain()
  const region = useRegion("new", service !== "web")
  const domains = useApiQuery({ ...workspaceDomainsQuery(workspace?.id ?? ""), enabled: Boolean(workspace) }).data
  const checked = useAddress(address, { web: service === "web", ours, domains, fixed: temporary })
  const problem = machines.data && me ? machineProblem(machines.data, target, service, mine) : undefined
  const portProblem = port.value ? undefined : port.text ? "Use 1 to 65535" : "Enter a port"
  const full = useFullPlan(service) !== undefined
  return {
    published,
    services: services ?? [],
    temporary,
    mine,
    usable,
    target,
    setMachine,
    forwardTo: (next: Machine, to?: PublishedService) => {
      setMachine(next)
      setPublished(to)
      // A service brings its port; the one typed for a machine stays with the next machine.
      if (to || published) port.set(String(to?.port ?? onlyPort(to?.ports) ?? ""))
    },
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
    hours: temporary && !wantedHours ? 1 : wantedHours,
    setHours,
    access,
    audience,
    gated,
    setAccess,
    team: defaultAccess === "team",
    ours,
    region,
    /** The plan has no room for a public address. */
    full,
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

/** What the server puts a new web tunnel's name under; none for a workspace on its own edges, which serve only its own domains. */
export function useOurDomain() {
  const workspace = useWorkspace()?.id ?? ""
  const answer = useQuery({ ...newSubdomainQuery(workspace, ""), enabled: Boolean(workspace) }).data
  const usual = useApiQuery(clientConfigQuery).data?.tunnel_base_domain
  return answer ? answer.domain : usual
}

export const nameRules = "Use 3 to 63 lowercase letters, numbers and dashes."

/** Why a name cannot stand under Paperboat's domain, before the server is asked. */
export function nameProblem(name: string) {
  if (name === "@") return "@ works only with a domain of your own."
  if (name.startsWith("*")) return "Wildcards work on your own domains only."
  return wellFormedSubdomain(name) ? undefined : nameRules
}

/** A name on your own domain: one label, @ for the domain itself, or * for every name, also deeper (*.test). */
export const ownNamePattern = /^(@|[a-z0-9]([a-z0-9-]*[a-z0-9])?|\*(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*)$/

/**
 * What the typed address means: `subdomain` under Paperboat's domain or `hostname` on your own (neither for a random one
 * on Paperboat's), with the line that says whether it can be had.
 */
function useAddress(
  { name, domain }: Address,
  { web, ours, domains, fixed }: { web: boolean; ours?: string; domains?: WorkspaceDomain[]; fixed: boolean },
) {
  const workspace = useWorkspace()?.id ?? ""
  const own = web ? domain || (ours ? "" : (usableDomains(domains)[0] ?? "")) : ""
  const subdomain = web && !own && !fixed ? name : ""
  const settled = useDebounced(subdomain, 400)
  const wrong = subdomain ? nameProblem(subdomain) : undefined
  const check = useQuery({
    ...newSubdomainQuery(workspace, settled),
    enabled: Boolean(workspace) && settled === subdomain && Boolean(subdomain) && !wrong,
  })
  const [random] = useShellState("tunnels/new-tunnel.tsx:random", randomName)
  if (own) {
    const problem =
      !name || (ownNamePattern.test(name) && !(fixed && name.startsWith("*")))
        ? undefined
        : "Use letters, numbers and dashes."
    const hostname = hostnameOf({ name: name || random, domain: own })
    const taken = domains?.some((each) =>
      each.used_by.some((use) => use.hostname === hostname && use.certificate_state !== "not_applicable"),
    )
    return {
      hostname,
      addressProblem: problem,
      addressNote:
        taken && !problem
          ? `Another tunnel uses ${hostname}.`
          : name
            ? "With HTTPS."
            : `Leave it empty for a random name, or type @ for ${own} itself.`,
    }
  }
  if (!web) return {} // a port's address is its region's name and a number, with nothing to choose
  if (!ours && domains) return { addressProblem: "Your own edges need a domain of yours. Add one first." }
  if (fixed) return { addressNote: "On your own machines you can choose the name." }
  if (!subdomain) return {}
  if (wrong) return { addressProblem: wrong }
  const answer = settled === subdomain ? check.data : undefined
  return {
    subdomain,
    addressProblem: answer && !answer.available ? answer.message : undefined,
    addressNote: answer?.available ? "Available." : check.isError ? undefined : "Checking…",
  }
}

/** Eight letters and digits, as unguessable as a random address on Paperboat's domain needs to be on yours. */
const randomName = () =>
  Array.from(crypto.getRandomValues(new Uint8Array(8)), (byte) => "abcdefghijkmnpqrstuvwxyz23456789"[byte % 32]).join(
    "",
  )

/** The team's policy lets this person create no tunnels on the team's machine. */
const refused = (machine: Machine) => Boolean(machine.owner_team_id) && !machine.permissions?.includes("tunnel_manage")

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
  if (!canTunnel(target)) return `Tunnels are off on ${target.alias}.`
  if (refused(target)) return `You can’t create tunnels on ${target.alias}. Ask an admin of the team.`
  if (service !== "web" && !mine(target)) return `${target.alias} isn’t yours: only a web app can be shared from it.`
}

export function LinkSettings({ settings }: { settings: ReturnType<typeof useLinkSettings> }) {
  const { published, temporary, port, portProblem, service } = settings
  // Always a line, so nothing below it moves while a name is typed.
  const note = settings.addressProblem ?? settings.addressNote ?? "Leave it empty for a random name."
  return (
    <>
      <ServiceChoice value={service} onChange={settings.setWeb} port={port.value} />
      <div className="flex flex-col gap-1.5">
        <div
          className={cn(
            "grid gap-3",
            service === "web" || published?.kind === "host_port"
              ? "grid-cols-[minmax(0,1fr)_6rem]"
              : "grid-cols-[minmax(0,1fr)_5rem_6rem]",
          )}
        >
          <Field className="min-w-0 gap-1.5">
            <FieldLabel>Forwards to</FieldLabel>
            <MachineChoice
              value={settings.target}
              service={published}
              services={settings.services}
              onChange={settings.forwardTo}
              usable={settings.usable}
              why={(machine) =>
                !canTunnel(machine)
                  ? undefined
                  : refused(machine)
                    ? "No access"
                    : settings.mine(machine) || service === "web"
                      ? undefined
                      : "Not yours"
              }
            />
          </Field>
          {service !== "web" && published?.kind !== "host_port" && (
            <ProtocolChoice value={service} onChange={settings.setProtocol} />
          )}
          <Field className="gap-1.5" data-invalid={Boolean(portProblem)}>
            <FieldLabel htmlFor="tunnel-port">Port</FieldLabel>
            {published?.port ? (
              <FixedField>{published.port}</FixedField>
            ) : (
              <PortInput port={port} placeholder={examplePorts[service]} invalid={Boolean(portProblem)} />
            )}
            {portProblem && <FieldError>{portProblem}</FieldError>}
          </Field>
        </div>
        {settings.problem && <p className="text-xs text-muted-foreground">{settings.problem}</p>}
      </div>
      {service === "web" && (
        <Field className="gap-1.5">
          <FieldLabel>Who can open it</FieldLabel>
          <AudienceChoice
            field
            name="new-tunnel"
            value={settings.audience}
            gated={settings.gated}
            onChange={settings.setAccess}
            team={settings.team}
          />
        </Field>
      )}
      {service === "web" && (
        <Field className="min-w-0 gap-1.5" data-invalid={Boolean(settings.addressProblem)}>
          <FieldLabel htmlFor="tunnel-address">Address</FieldLabel>
          <AddressInput
            id="tunnel-address"
            value={settings.address}
            onChange={settings.setAddress}
            ours={settings.ours}
            fixed={temporary ? "" : undefined}
            invalid={Boolean(settings.addressProblem)}
            describedBy="tunnel-address-note"
          />
          <p
            id="tunnel-address-note"
            role="status"
            data-sentence
            className={cn(
              "text-xs break-all text-muted-foreground",
              settings.addressProblem && "break-normal text-destructive",
            )}
          >
            {note}
          </p>
        </Field>
      )}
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
                temporary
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
          {settings.hours
            ? "Runs in the background, then ends by itself."
            : "Runs in the background, also after a restart."}
        </p>
      </div>
    </>
  )
}
