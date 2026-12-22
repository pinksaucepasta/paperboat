"use client"

import { useMachines, useWorkspace, type Machine } from "@/lib/api"
import { Choice } from "@/components/choice"
import { HostnameInput } from "@/components/domains/hostname-input"
import { AudienceChoice, useBrowserGated, type Mode } from "@/components/tunnels/free-browser-gate"
import { MachineChoice, usePort } from "@/components/tunnels/machine-choice"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { useShellState } from "@/lib/use-shell-state"

/*
 * What New preview and New tunnel both ask, under the same names and in the same order: Machine, Port, Who can open
 * it, How long, Address. What only a tunnel has (its name, web or UDP) follows them in its own dialog.
 */

type Kind = "preview" | "tunnel"

/** The time limits both offer, in hours; a tunnel can also go without one (0). */
const lifetimes = [
  { value: "1", label: "1 hour" },
  { value: "8", label: "8 hours" },
  { value: "24", label: "24 hours" },
]
const unlimited = { value: "0", label: "Until you delete it" }
const addresses = [
  { value: "generated", label: "Generated" },
  { value: "own", label: "On your domain" },
]

/** Under a new link's generated address, when it also gets one on your domain. */
export const alsoAt = (hostname: string) => `Also at ${hostname} once it is set up.`

export function useLinkSettings(kind: Kind, usable: (machine: Machine) => boolean, machine?: Machine) {
  const workspace = useWorkspace()
  const machines = useMachines(true)
  const [chosen, setMachine] = useShellState<Machine | undefined>(`tunnels/new-${kind}.tsx:chosen`, machine)
  const port = usePort()
  const [chosenAccess, setAccess] = useShellState<Mode | undefined>(`tunnels/new-${kind}.tsx:access`, undefined)
  const defaultAccess = workspace?.default_access[`${kind}s`] ?? "private"
  const [hours, setHours] = useShellState(`tunnels/new-${kind}.tsx:hours`, kind === "preview" ? 1 : 0)
  // "Generated" (a random address) or a name on one of your domains.
  const [own, setOwn] = useShellState(`tunnels/new-${kind}.tsx:ownAddress`, false)
  const [hostname, setHostname] = useShellState(`tunnels/new-${kind}.tsx:hostname`, "")
  const hostnameProblem =
    own && hostname && !/^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$/.test(hostname)
      ? "Enter an address like demo.acme.dev."
      : undefined
  return {
    kind,
    machines: machines.data,
    target: chosen ?? machines.data?.find(usable),
    setMachine,
    port,
    access: chosenAccess ?? defaultAccess,
    setAccess,
    team: defaultAccess === "team",
    hours,
    setHours,
    own,
    setOwn,
    hostname,
    setHostname,
    hostnameProblem,
    addressReady: !own || Boolean(hostname && !hostnameProblem),
  }
}

export function LinkSettings({
  settings,
  usable,
  why,
  problem,
  udp,
}: {
  settings: ReturnType<typeof useLinkSettings>
  usable: (machine: Machine) => boolean
  why?: (machine: Machine) => string | undefined
  /** Why nothing can be created on the machine. */
  problem?: string
  /** A UDP service: nobody signs in to it, and it answers only at the generated address. */
  udp?: boolean
}) {
  const { kind, port, own, hostnameProblem } = settings
  const gated = useBrowserGated()
  const choices = kind === "tunnel" ? [unlimited, ...lifetimes] : lifetimes
  const onOwn = own && !udp
  return (
    <>
      <div className="grid grid-cols-[minmax(0,1fr)_6rem] gap-3">
        <Field className="min-w-0 gap-1.5">
          <FieldLabel>Machine</FieldLabel>
          <MachineChoice value={settings.target} onChange={settings.setMachine} usable={usable} why={why} />
        </Field>
        <Field className="gap-1.5">
          <FieldLabel htmlFor={`${kind}-port`}>Port</FieldLabel>
          <Input
            id={`${kind}-port`}
            autoFocus
            inputMode="numeric"
            value={port.text}
            onChange={(event) => port.set(event.target.value)}
            aria-invalid={port.text !== "" && !port.value}
            className="font-mono"
          />
        </Field>
      </div>
      {problem && <p className="text-sm text-muted-foreground">{problem}</p>}
      <div className="flex flex-col gap-2">
        {/* The defaults, each changeable in place. */}
        <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 text-sm [&_dt]:text-muted-foreground">
          <dt>Who can open it</dt>
          <dd>
            {udp ? (
              <span className="font-medium">Anyone, without signing in</span>
            ) : (
              <AudienceChoice
                name={`new-${kind}`}
                value={settings.access}
                gated={gated}
                onChange={settings.setAccess}
                team={settings.team}
              />
            )}
          </dd>
          <dt>How long</dt>
          <dd>
            <Choice
              name={`${kind}-lifetime`}
              label={choices.find((entry) => entry.value === String(settings.hours))!.label}
              value={String(settings.hours)}
              options={choices}
              onChange={(value) => settings.setHours(Number(value))}
            />
          </dd>
          <dt>Address</dt>
          <dd>
            <Choice
              name={`${kind}-address`}
              label={addresses[onOwn ? 1 : 0].label}
              value={onOwn ? "own" : "generated"}
              options={udp ? addresses.slice(0, 1) : addresses}
              onChange={(value) => settings.setOwn(value === "own")}
            />
          </dd>
        </dl>
        {onOwn && (
          <Field className="gap-1.5">
            <HostnameInput
              autoFocus
              value={settings.hostname}
              onChange={settings.setHostname}
              invalid={Boolean(hostnameProblem)}
              placeholder="demo"
            />
            {hostnameProblem && <FieldError>{hostnameProblem}</FieldError>}
          </Field>
        )}
      </div>
    </>
  )
}
