"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { ApiError, clientConfigQuery, useApiQuery, useMachine, useWorkspace, type Machine } from "@/lib/api"
import {
  canonicalPorts,
  defaultName,
  publishService,
  serviceNamePattern,
  targetProblem,
  validPort,
  type Service,
  type ServiceKind,
  type ServiceScope,
} from "@/lib/services"
import { useShellState } from "@/lib/use-shell-state"
import { ErrorMessage } from "@/components/error-reference"
import { MachinePicker } from "@/components/machine-picker"
import { ExitNode } from "@/components/services/exit-nodes"
import { nameRule, portRule } from "@/components/services/service-dialogs"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"

/** What someone wants from a machine: a service of one kind, or to browse through it (an exit node, no service). */
type Wish = ServiceKind | "exit"

/** What the dialog opens with; a found host fills in everything (`hints`: the names it announced). */
export type PublishDraft = {
  machineId?: string
  kind?: Wish
  target?: string
  hints?: string[]
  /** As typed in the ports field: "22, 53/udp". */
  ports?: string
}

/** One line beside three others on a phone too, where the hint below says "everything". */
const wholeNetwork = (
  <>
    <span className="max-sm:hidden">Whole network</span>
    <span className="sm:hidden">Network</span>
  </>
)
const wishes: { value: Wish; label: React.ReactNode; hint: (machine: string) => string }[] = [
  { value: "port", label: "App", hint: (machine) => `Open an app on ${machine} by name (a port).` },
  { value: "host", label: "Device", hint: (machine) => `Reach one computer, NAS or printer on ${machine}’s network.` },
  { value: "subnet", label: wholeNetwork, hint: (machine) => `Reach everything on ${machine}’s network (a subnet).` },
  { value: "exit", label: "Browse", hint: (machine) => `Go out to the internet through ${machine} (an exit node).` },
]
const scopes: { value: ServiceScope; label: string }[] = [
  { value: "machine", label: "One machine" },
  { value: "all_machines", label: "All machines" },
  { value: "top_level", label: "Top level" },
]

const Toggle = <T extends string>({
  value,
  options,
  onChange,
}: {
  value: T
  options: { value: T; label: React.ReactNode; disabled?: boolean }[]
  onChange: (value: T) => void
}) => (
  <ToggleGroup
    value={[value]}
    onValueChange={(next) => next[0] && onChange(next[0] as T)}
    variant="segmented"
  >
    {options.map((option) => (
      <ToggleGroupItem key={option.value} value={option.value} disabled={option.disabled}>
        {option.label}
      </ToggleGroupItem>
    ))}
  </ToggleGroup>
)

/**
 * Publish a port, a host or a subnet, or offer a machine to browse through. `machine` fixes the machine (its own Services
 * tab); elsewhere it is picked.
 */
export function PublishDialog({
  machine: fixed,
  draft,
  onClose,
  onPublished,
}: {
  machine?: Machine
  draft?: PublishDraft
  onClose: () => void
  onPublished: (service: Service) => void
}) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  // Owners and admins (everyone in a personal workspace) publish names that cover more than one machine.
  const wide = workspace?.kind === "personal" || workspace?.role === "owner" || workspace?.role === "admin"
  const domain = useApiQuery(clientConfigQuery).data?.local_access_base_domain
  const [wish, setWish] = useShellState<Wish>("services/publish-dialog.tsx:kind", draft?.kind ?? "port")
  const browse = wish === "exit"
  const kind = browse ? "port" : wish
  const [scope, setScope] = useShellState<ServiceScope>("services/publish-dialog.tsx:scope", "machine")
  const [machineId, setMachineId] = useShellState<string | null>(
    "services/publish-dialog.tsx:machineId",
    fixed?.id ?? draft?.machineId ?? null,
  )
  const [nameText, setNameText] = useShellState("services/publish-dialog.tsx:name", "")
  const [portText, setPortText] = useShellState("services/publish-dialog.tsx:port", "")
  const [targetText, setTargetText] = useShellState("services/publish-dialog.tsx:target", draft?.target ?? "")
  const [portsText, setPortsText] = useShellState("services/publish-dialog.tsx:ports", draft?.ports?.replaceAll(",", ", ") ?? "")
  const machine = useMachine(fixed ? null : machineId).data ?? fixed
  const needsMachine = browse || kind !== "port" || scope !== "all_machines"

  const target = targetText.trim()
  const port = Number(portText)
  const ports = canonicalPorts(portsText)
  const targetIssue = kind === "port" ? undefined : targetProblem(kind, target)
  const portIssue = portText && !validPort(port) ? portRule : undefined
  const portsIssue = portsText.trim() && !ports ? "Use ports and ranges, like 22, 8000-8100, 53/udp." : undefined
  // A host or subnet has a name of its own; a port needs one.
  const suggested = kind !== "port" && target && !targetIssue ? defaultName(kind, target, draft?.hints) : ""
  const typed = nameText.trim().toLowerCase()
  const name = typed || suggested
  const nameIssue = typed && !serviceNamePattern.test(typed) ? nameRule : undefined
  const denied = machine && needsMachine && !machine.can_manage ? "You can’t manage this machine." : undefined
  const ready =
    name &&
    !nameIssue &&
    (!needsMachine || machineId) &&
    !denied &&
    (kind === "port" ? portText && !portIssue : target && !targetIssue) &&
    (kind !== "host" || !portsIssue)

  const publish = useMutation({
    mutationFn: () =>
      publishService(workspace?.id ?? "", {
        name,
        kind,
        ...(needsMachine && machineId && { machine_id: machineId }),
        ...(kind === "port" ? { port, scope } : { target }),
        ...(kind === "host" && ports && { ports }),
      }),
    onSuccess: async (service) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["services"] }),
        queryClient.invalidateQueries({ queryKey: ["discovered"] }),
      ])
      onPublished(service)
    },
  })
  const refusal = publish.error instanceof ApiError ? publish.error.code : undefined
  const nameTaken = Boolean(refusal?.startsWith("name_"))
  const targetRefused = refusal === "target_refused"
  const failure = publish.isError && <ErrorMessage error={publish.error} />
  const edit = (set: (value: string) => void) => (event: React.ChangeEvent<HTMLInputElement>) => {
    publish.reset()
    set(event.target.value)
  }
  const label = machine?.alias ?? "the machine"
  const middle = kind === "port" && scope !== "machine" ? (scope === "top_level" ? "" : "<machine>.") : `${machine?.alias ?? "<machine>"}.`
  const mono = { autoComplete: "off", spellCheck: false, className: "font-mono" }

  return (
    <Dialog open onOpenChange={(next) => !next && !publish.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>New service</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (!browse && ready && !publish.isPending) publish.mutate()
          }}
        >
          <Field className="gap-1.5">
            <FieldLabel>What</FieldLabel>
            <Toggle value={wish} options={wishes} onChange={setWish} />
            <span className="text-xs text-muted-foreground">
              {wishes.find((option) => option.value === wish)?.hint(label)}
            </span>
          </Field>
          {needsMachine && !fixed && (
            <Field className="gap-1.5" data-invalid={Boolean(denied)}>
              <FieldLabel>{kind === "port" && !browse ? "Machine" : "Through"}</FieldLabel>
              <MachinePicker field value={machineId} onChange={setMachineId} />
              {denied && <FieldError>{denied}</FieldError>}
            </Field>
          )}
          {browse ? (
            machine && <ExitNode machine={machine} />
          ) : (
            <>
              {kind === "port" ? (
                <Field data-invalid={Boolean(portIssue)} className="gap-1.5">
                  <FieldLabel htmlFor="service-port">Port</FieldLabel>
                  <Input
                    id="service-port"
                    autoFocus
                    inputMode="numeric"
                    placeholder="8096"
                    value={portText}
                    onChange={edit(setPortText)}
                    aria-invalid={Boolean(portIssue)}
                    {...mono}
                  />
                  {portIssue && <FieldError>{portIssue}</FieldError>}
                </Field>
              ) : (
                <Field key={kind} data-invalid={Boolean(targetIssue) || targetRefused} className="gap-1.5">
                  <FieldLabel htmlFor="service-target">{kind === "host" ? "Its address on the network" : "Range"}</FieldLabel>
                  <Input
                    id="service-target"
                    autoFocus
                    placeholder={kind === "host" ? "192.168.1.20" : "192.168.1.0/24"}
                    value={targetText}
                    onChange={edit(setTargetText)}
                    aria-invalid={Boolean(targetIssue) || targetRefused}
                    {...mono}
                  />
                  {targetIssue || targetRefused ? (
                    <FieldError>{targetIssue ?? failure}</FieldError>
                  ) : (
                    kind === "subnet" && (
                      <span className="text-xs text-muted-foreground">
                        A host gets its own address when it is found or first used.
                      </span>
                    )
                  )}
                </Field>
              )}
              <Field data-invalid={Boolean(nameIssue) || nameTaken} className="gap-1.5">
                <FieldLabel htmlFor="service-name" className="flex justify-between">
                  Name
                  {kind !== "port" && <span className="font-normal text-muted-foreground">Optional</span>}
                </FieldLabel>
                <Input
                  id="service-name"
                  placeholder={suggested || (kind === "port" ? "jellyfin" : kind === "host" ? "nas" : "office")}
                  value={nameText}
                  onChange={edit(setNameText)}
                  aria-invalid={Boolean(nameIssue) || nameTaken}
                  {...mono}
                />
                {nameIssue || nameTaken ? (
                  <FieldError>{nameIssue ?? failure}</FieldError>
                ) : (
                  name &&
                  domain &&
                  kind !== "subnet" && (
                    <span className="truncate font-mono text-xs text-muted-foreground">
                      https://{name}.{middle}
                      {domain}
                    </span>
                  )
                )}
              </Field>
              {kind === "port" && (
                <Field className="gap-1.5">
                  <FieldLabel>Applies to</FieldLabel>
                  <Toggle
                    value={scope}
                    options={scopes.map((option) => ({ ...option, disabled: option.value !== "machine" && !wide }))}
                    onChange={setScope}
                  />
                  {!wide && (
                    <span className="text-xs text-muted-foreground">
                      Names for all machines or at the top level need a workspace owner or admin.
                    </span>
                  )}
                </Field>
              )}
              {kind === "host" && (
                <Field data-invalid={Boolean(portsIssue)} className="gap-1.5">
                  <FieldLabel htmlFor="service-ports" className="flex justify-between">
                    Ports <span className="font-normal text-muted-foreground">Optional</span>
                  </FieldLabel>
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
                    <span className="text-xs text-muted-foreground">Common ports are found for you.</span>
                  )}
                </Field>
              )}
              {machine && needsMachine && !machine.online && (
                <p className="text-xs text-muted-foreground">{machine.alias} is offline. It works once it is back.</p>
              )}
              {failure && !nameTaken && !targetRefused && <p className="text-sm text-destructive">{failure}</p>}
              <DialogFooter>
                <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={publish.isPending}>
                  Cancel
                </Button>
                <Button type="submit" size="lg" disabled={!ready || publish.isPending}>
                  {publish.isPending ? "Publishing…" : "Publish"}
                </Button>
              </DialogFooter>
            </>
          )}
        </form>
      </DialogContent>
    </Dialog>
  )
}
