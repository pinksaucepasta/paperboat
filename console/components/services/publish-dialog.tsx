"use client"

import { CaretUpDownIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { ApiError, meQuery, useApiQuery, useMachine, useMachines, useWorkspace, type Machine } from "@/lib/api"
import {
  allServicesQuery,
  canonicalPorts,
  defaultAppName,
  defaultName,
  deviceExample,
  exitNodeChanged,
  exitOffered,
  mayOfferExit,
  neighborPorts,
  publishService,
  serviceAddress,
  serviceNamePattern,
  setExitNode,
  subnetHostsQuery,
  targetProblem,
  validPort,
  type Service,
  type ServiceScope,
} from "@/lib/services"
import { useMachineDomains } from "@/lib/machine-domains"
import { useShellState } from "@/lib/use-shell-state"
import { FieldName } from "@/components/fields"
import { ErrorMessage } from "@/components/error-reference"
import { InfoTip } from "@/components/info-tip"
import { MachinePicker } from "@/components/machine-picker"
import { DevicePorts, ListeningApps, OnItsNetwork } from "@/components/services/discovery"
import { RunsOnPicker, type Place } from "@/components/services/runs-on-picker"
import { nameRule, portRule } from "@/components/services/service-dialogs"
import { Segmented, typeLabels, type ServiceType } from "@/components/services/service-types"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/dropdown-menu"
import { Field, FieldError, FieldLabel, FieldTitle } from "@/components/ui/field"
import { Input } from "@/components/input"
import { cleanInput } from "@/lib/lowercase"

/** What the dialog opens with; a subnet's host fills in everything (`hints`: the names it announced). */
export type PublishDraft = {
  machineId?: string
  kind?: ServiceType
  target?: string
  hints?: string[]
  place?: Place
  /** Scan the machine's network as soon as the dialog shows it (search's "Scan a machine's network"). */
  scan?: boolean
}

const scopes: ServiceScope[] = ["top_level", "machine", "all_machines"]
const mono = { autoComplete: "off", spellCheck: false, className: "font-mono" }

/**
 * New service: the machine, what of it (an app, a device or a network near it, or the machine as an exit node), then
 * what was found there to choose from. `machine` fixes the machine (its own Services tab); elsewhere it is picked.
 */
export function PublishDialog({
  machine: fixed,
  draft,
  onClose,
  onPublished,
  onOffered,
}: {
  machine?: Machine
  draft?: PublishDraft
  onClose: () => void
  onPublished: (service: Service) => void
  onOffered: (machineId: string) => void
}) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const me = useApiQuery(meQuery).data
  // Owners and admins (everyone in a personal workspace) publish names that cover more than one machine.
  const wide = workspace?.kind === "personal" || workspace?.role === "owner" || workspace?.role === "admin"
  const [domain] = useMachineDomains()
  const [kind, setKind] = useShellState<ServiceType>("services/publish-dialog.tsx:kind", draft?.kind ?? "port")
  // Null until it is chosen: a device has the short name, where one may set it, and the rest a name under the machine.
  const [chosenScope, setScope] = useShellState<ServiceScope | null>("services/publish-dialog.tsx:scope", null)
  const scope = chosenScope ?? (kind === "host" && wide ? "top_level" : "machine")
  const [picked, setPicked] = useShellState<string | null>(
    "services/publish-dialog.tsx:machineId",
    draft?.machineId ?? null,
  )
  // Null until it is typed: the name follows what is chosen.
  const [nameText, setNameText] = useShellState<string | null>("services/publish-dialog.tsx:name", null)
  // What the app runs on when that is not the machine itself.
  const [place, setPlace] = useShellState<Place | null>("services/publish-dialog.tsx:place", draft?.place ?? null)
  const [portText, setPortText] = useShellState("services/publish-dialog.tsx:port", "")
  const [targetText, setTargetText] = useShellState("services/publish-dialog.tsx:target", draft?.target ?? "")
  const [hints, setHints] = useShellState<string[]>("services/publish-dialog.tsx:hints", draft?.hints ?? [])
  const [portsText, setPortsText] = useShellState("services/publish-dialog.tsx:ports", "")
  // Once: another machine or type chosen in the dialog, and back, does not scan again.
  const [scanDue, setScanDue] = useState(Boolean(draft?.scan))
  const only = useMachines(false, !fixed).data
  const machineId = fixed?.id ?? picked ?? (only?.length === 1 ? only[0].id : null)
  const machine = useMachine(fixed ? null : machineId).data ?? fixed
  const app = kind === "port"
  const lan = kind === "host" || kind === "subnet" ? kind : undefined
  const published = useApiQuery({
    ...allServicesQuery(workspace?.id ?? "", machineId ?? undefined, ""),
    enabled: Boolean(workspace && machineId && app && place),
  }).data?.items
  const on = app && place ? published?.find((service) => service.id === place.on) : undefined
  const near = useApiQuery({
    ...subnetHostsQuery(workspace?.id ?? "", place?.on ?? "", place?.target ?? "", 1),
    enabled: Boolean(workspace && app && place?.target),
  }).data?.items.find((host) => host.ip === place?.target)
  // The published device the app gets its name under; a device found in a network has no name of its own.
  const device = on?.kind === "host" ? on.name : undefined
  const everywhere = app && scope === "all_machines"

  const target = targetText.trim()
  const port = Number(portText)
  const ports = canonicalPorts(portsText)
  const targetIssue = lan && targetProblem(lan, target)
  const portIssue = portText && !validPort(port) ? portRule : undefined
  const portsIssue = portsText.trim() && !ports ? "Use ports and ranges, like 22, 8000-8100, 53/udp." : undefined
  const suggested = app
    ? portText && !portIssue
      ? defaultAppName(port)
      : ""
    : lan && target && !targetIssue
      ? defaultName(lan, target, hints)
      : ""
  const typed = nameText?.trim()
  const name = typed || suggested
  const nameIssue = typed && !serviceNamePattern.test(typed) ? nameRule : undefined
  // Whoever only looks after the machine names its own ports; what is behind it stays with who manages it.
  const own = machine?.can_maintain && !machine.can_manage
  const may =
    machine && (kind === "exit" ? mayOfferExit(machine, me) : app && !place ? machine.can_maintain : machine.can_manage)
  const denied = machine && !everywhere && !may ? `You can’t manage ${machine.alias}.` : undefined
  const offered = kind === "exit" && machine && exitOffered(machine, workspace?.id ?? "")
  const ready =
    machineId &&
    !denied &&
    (kind === "exit"
      ? machine && !offered
      : name &&
        !nameIssue &&
        (app ? portText && !portIssue && (!place || on) : target && !targetIssue) &&
        (kind !== "host" || !portsIssue))

  const publish = useMutation({
    mutationFn: async () => {
      if (kind === "exit") return setExitNode(workspace?.id ?? "", machineId ?? "", true)
      return publishService(workspace?.id ?? "", {
        name,
        kind: app && place ? "host_port" : (kind as "port" | "host" | "subnet"),
        ...(!everywhere && machineId && { machine_id: machineId }),
        ...(app ? { port, ...place } : { target }),
        scope,
        ...(kind === "host" && ports && { ports }),
      })
    },
    onSuccess: async (made) => {
      if ("offered" in made) {
        exitNodeChanged(queryClient, workspace?.id ?? "", machineId ?? "", made.offered)
        return onOffered(machineId ?? "")
      }
      await Promise.all(
        [["services"], ["discovered"], ["listening"]].map((queryKey) => queryClient.invalidateQueries({ queryKey })),
      )
      onPublished(made)
    },
  })
  const refusal = publish.error instanceof ApiError ? publish.error.code : undefined
  const nameTaken = Boolean(refusal?.startsWith("name_"))
  const targetRefused = refusal === "target_refused"
  const failure = publish.isError && <ErrorMessage error={publish.error} />
  const edit = (set: (value: string) => void) => (event: React.ChangeEvent<HTMLInputElement>) => {
    publish.reset()
    // Names, hosts and ranges are all lowercase (the server takes an IPv6 range in no other form).
    set(cleanInput(event.target))
  }
  const choose = (next: { port?: string; target?: string; hints?: string[]; ports?: string } = {}) => {
    publish.reset()
    setNameText(null)
    setPortText(next.port ?? "")
    setTargetText(next.target ?? "")
    setHints(next.hints ?? [])
    setPortsText(next.ports?.replaceAll(",", ", ") ?? "")
  }

  const nameField = (
    <Field data-invalid={Boolean(nameIssue) || nameTaken} className="gap-1.5">
      <FieldLabel htmlFor="service-name">Name</FieldLabel>
      <Input
        id="service-name"
        placeholder={suggested || (app ? "jellyfin" : kind === "host" ? "nas" : "office")}
        value={nameText ?? suggested}
        onChange={edit(setNameText)}
        aria-invalid={Boolean(nameIssue) || nameTaken}
        {...mono}
      />
      {(nameIssue || nameTaken) && <FieldError>{nameIssue ?? failure}</FieldError>}
    </Field>
  )

  return (
    <Dialog open onOpenChange={(next) => !next && !publish.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{fixed ? `New service on ${fixed.alias}` : "New service"}</DialogTitle>
        </DialogHeader>
        <form
          className="flex min-w-0 flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (ready && !publish.isPending) publish.mutate()
          }}
        >
          <Field className="gap-1.5">
            <FieldTitle>What</FieldTitle>
            <Segmented
              label="What"
              value={kind}
              options={own ? { port: typeLabels.port, exit: typeLabels.exit } : typeLabels}
              onChange={(next) => {
                setKind(next)
                setScope(null)
                if (next !== "port") setPlace(null)
                choose()
              }}
            />
          </Field>
          {app && (
            <Field className="gap-1.5">
              <FieldTitle>Runs on</FieldTitle>
              <RunsOnPicker
                fixed={fixed}
                machine={machine}
                place={place}
                selectedDevice={on}
                onSelect={(nextMachineId, nextPlace) => {
                  if (!fixed) setPicked(nextMachineId)
                  setPlace(nextPlace)
                  setScope(null)
                  choose()
                }}
              />
            </Field>
          )}
          {!app && !fixed && (
            <Field className="gap-1.5">
              <FieldTitle>Machine</FieldTitle>
              <MachinePicker
                field
                value={machineId}
                onChange={(id) => {
                  setPicked(id)
                  setPlace(null)
                  setScope(null)
                  choose()
                }}
              />
            </Field>
          )}
          {machine && denied && <p className="text-muted-foreground">{denied}</p>}
          {machine && !denied && app && (
            <>
              {place ? (
                <DevicePorts
                  device={place.target ? near : on}
                  port={portText}
                  onPick={(next) => choose({ port: String(next) })}
                />
              ) : (
                <ListeningApps machine={machine} port={portText} onPick={(next) => choose({ port: String(next) })} />
              )}
              <div className="grid grid-cols-[6rem_minmax(0,1fr)] gap-3">
                <Field data-invalid={Boolean(portIssue)} className="gap-1.5">
                  <FieldLabel htmlFor="service-port">Port</FieldLabel>
                  <Input
                    id="service-port"
                    inputMode="numeric"
                    placeholder="8096"
                    value={portText}
                    onChange={edit(setPortText)}
                    aria-invalid={Boolean(portIssue)}
                    {...mono}
                  />
                </Field>
                {nameField}
                {portIssue && <FieldError className="col-span-2 -mt-1.5">{portIssue}</FieldError>}
              </div>
              {domain && (
                <Field className="gap-1.5">
                  <FieldTitle>Address</FieldTitle>
                  <AddressChoice
                    addressOf={(each) =>
                      serviceAddress(name || "<name>", each, (device && on?.names?.[0]) || machine.alias, domain)
                    }
                    under={device ?? machine.alias}
                    scopes={place ? ["top_level", "machine"] : scopes}
                    scope={scope}
                    refusal={(each) => each !== "machine" && !wide && "admins only"}
                    onChange={setScope}
                  />
                </Field>
              )}
            </>
          )}
          {machine && !denied && lan && (
            <>
              <OnItsNetwork
                key={`${machine.id}:${lan}`}
                machine={machine}
                kind={lan}
                target={target}
                scanNow={scanDue && machine.id === draft?.machineId && lan === draft.kind}
                onScanNow={() => setScanDue(false)}
                onPick={(next, device) =>
                  choose({ target: next, ...(device && { hints: device.names, ports: neighborPorts(device) }) })
                }
              />
              <div className="grid grid-cols-2 gap-3">
                <Field key={lan} data-invalid={Boolean(targetIssue) || targetRefused} className="gap-1.5">
                  <FieldLabel htmlFor="service-target">{lan === "host" ? "IP or DNS name" : "Range"}</FieldLabel>
                  <Input
                    id="service-target"
                    placeholder={lan === "host" ? "192.168.1.20" : "192.168.1.0/24"}
                    value={targetText}
                    onChange={edit((value) => {
                      setTargetText(value)
                      setHints([])
                    })}
                    aria-invalid={Boolean(targetIssue) || targetRefused}
                    {...mono}
                  />
                </Field>
                {nameField}
                {(targetIssue || targetRefused) && (
                  <FieldError className="col-span-2 -mt-1.5">{targetIssue ?? failure}</FieldError>
                )}
              </div>
              {lan === "host" && (
                <Field data-invalid={Boolean(portsIssue)} className="gap-1.5">
                  <FieldName htmlFor="service-ports" optional>
                    Ports
                  </FieldName>
                  <Input
                    id="service-ports"
                    placeholder="22, 80, 53/udp"
                    value={portsText}
                    onChange={edit(setPortsText)}
                    aria-invalid={Boolean(portsIssue)}
                    {...mono}
                  />
                  {portsIssue ? (
                    <FieldError>{portsIssue}</FieldError>
                  ) : (
                    <span className="text-xs text-muted-foreground">Common ones are found.</span>
                  )}
                </Field>
              )}
              {domain && (
                <Field className="gap-1.5">
                  <FieldTitle>
                    Address
                    {lan === "subnet" && (
                      <InfoTip label="About addresses in a network">
                        Every device gets an address like this one, for SSH. Open the network after publishing to find
                        each device’s IP for browsers and other programs.
                      </InfoTip>
                    )}
                  </FieldTitle>
                  {lan === "host" ? (
                    <AddressChoice
                      addressOf={(each) => serviceAddress(name || "<name>", each, machine.alias, domain)}
                      under={machine.alias}
                      scopes={scopes}
                      scope={scope}
                      refusal={(each) =>
                        each === "all_machines" ? "apps only" : each === "top_level" && !wide && "admins only"
                      }
                      onChange={setScope}
                    />
                  ) : (
                    <span className="truncate text-muted-foreground">
                      Example <span className="font-mono">{`${deviceExample(target)}.${machine.alias}.${domain}`}</span>
                    </span>
                  )}
                </Field>
              )}
            </>
          )}
          {machine && !denied && kind === "exit" && (
            <p className="text-muted-foreground">
              {offered
                ? `${machine.alias} is already an exit node.`
                : `Browse the internet through ${machine.alias}, wherever you are.`}
              {!machine.online && ` ${machine.alias} is offline. It works once it is back.`}
            </p>
          )}
          {failure && !nameTaken && !targetRefused && <p className="text-sm text-destructive">{failure}</p>}
          <DialogFooter>
            <Button type="button" variant="outline" size="lg" onClick={onClose} disabled={publish.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!ready || publish.isPending}>
              {kind === "exit"
                ? publish.isPending
                  ? "Offering…"
                  : "Offer as exit node"
                : publish.isPending
                  ? "Publishing…"
                  : "Publish"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

/** The address it will have. It opens the other two it could have instead, each written out. */
function AddressChoice({
  addressOf,
  under,
  scopes,
  scope,
  refusal,
  onChange,
}: {
  addressOf: (scope: ServiceScope) => string
  /** The machine or the device in the longer address. */
  under: string
  scopes: ServiceScope[]
  scope: ServiceScope
  /** Why this one cannot be chosen. */
  refusal: (scope: ServiceScope) => string | false
  onChange?: (scope: ServiceScope) => void
}) {
  const labels = { top_level: "Short name", machine: `Under ${under}`, all_machines: "On every machine" }
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        aria-label={`Address: ${addressOf(scope)}`}
        title={addressOf(scope)}
        render={
          <Button
            type="button"
            variant="outline"
            className="w-full min-w-0 justify-between border-input bg-input/20 font-mono font-normal dark:bg-input/30"
          />
        }
      >
        <span className="truncate">{addressOf(scope)}</span>
        <CaretUpDownIcon className="text-muted-foreground" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="w-(--anchor-width)">
        <DropdownMenuRadioGroup value={scope} onValueChange={(next) => onChange?.(next as ServiceScope)}>
          {scopes.map((value) => (
            <DropdownMenuRadioItem key={value} value={value} disabled={Boolean(refusal(value))} closeOnClick>
              <span className="flex min-w-0 flex-col">
                <span className="truncate font-mono" title={addressOf(value)}>
                  {addressOf(value)}
                </span>
                <span className="truncate text-muted-foreground">
                  {labels[value]}
                  {refusal(value) && ` · ${refusal(value)}`}
                </span>
              </span>
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
