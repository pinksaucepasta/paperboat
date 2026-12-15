"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { toast } from "sonner"
import { ApiError, clientConfigQuery, useApiQuery, useMachine, type Machine } from "@/lib/api"
import { sections } from "@/lib/sections"
import {
  canonicalPorts,
  publishService,
  serviceAddress,
  serviceNamePattern,
  targetProblem,
  validPort,
  type ServiceKind,
  type ServicePublish,
  type ServiceScope,
} from "@/lib/services"
import { useShellState } from "@/lib/use-shell-state"
import { ErrorMessage } from "@/components/error-reference"
import { MachinePicker } from "@/components/machine-picker"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"

/** What a "Publish" button opens the dialog with; a discovered host fills every field. */
export type PublishDraft = { machineId?: string; kind?: ServiceKind; name?: string; target?: string; ports?: string }

const kinds: { value: ServiceKind; label: string }[] = [
  { value: "port", label: "This machine’s port" },
  { value: "host", label: "A host on its network" },
  { value: "subnet", label: "A whole network range" },
]
const scopes: { value: ServiceScope; label: string }[] = [
  { value: "machine", label: "One machine" },
  { value: "all_machines", label: "All machines" },
  { value: "top_level", label: "Top level" },
]

/**
 * One page: what to publish, its name, and a review of the address it gets. `machine` fixes the machine (a machine's
 * own Services tab); `wide` lets owners and admins publish for managers' machines and use the wider scopes.
 */
export function PublishDialog({
  machine,
  draft,
  wide,
  onClose,
}: {
  machine?: Machine
  draft?: PublishDraft
  wide: boolean
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const domain = useApiQuery(clientConfigQuery).data?.local_access_base_domain ?? ""
  const [kind, setKind] = useShellState<ServiceKind>("services/publish-dialog.tsx:kind", draft?.kind ?? "port")
  const [scope, setScope] = useShellState<ServiceScope>("services/publish-dialog.tsx:scope", "machine")
  const [machineId, setMachineId] = useShellState<string | null>(
    "services/publish-dialog.tsx:machineId",
    machine?.id ?? draft?.machineId ?? null,
  )
  const [nameText, setNameText] = useShellState("services/publish-dialog.tsx:name", draft?.name ?? "")
  const [portText, setPortText] = useShellState("services/publish-dialog.tsx:port", "")
  const [targetText, setTargetText] = useShellState("services/publish-dialog.tsx:target", draft?.target ?? "")
  const [allPorts, setAllPorts] = useShellState("services/publish-dialog.tsx:allPorts", draft?.ports ? draft.ports === "all" : true)
  const [portsText, setPortsText] = useShellState(
    "services/publish-dialog.tsx:ports",
    draft?.ports && draft.ports !== "all" ? draft.ports : "",
  )
  const picked = useMachine(machine ? null : machineId).data ?? machine
  const lan = kind !== "port"
  const effectiveScope = lan ? "machine" : scope
  const needsMachine = lan || scope !== "all_machines"

  const name = nameText.trim().toLowerCase()
  const port = Number(portText)
  const target = targetText.trim()
  const ports = allPorts ? "all" : canonicalPorts(portsText)
  const nameProblem =
    name && !serviceNamePattern.test(name) ? "Use lowercase letters, digits and dashes. Not only digits." : undefined
  const portProblem = portText && !validPort(port) ? "A port is a number from 1 to 65535." : undefined
  const hostProblem = lan ? targetProblem(kind as "host" | "subnet", target) : undefined
  const portsProblem = !allPorts && portsText && !ports ? "Use ports like 22, 80, 8000-8100. Up to 32 ranges." : undefined
  const denied = picked && !wide && !picked.can_manage ? "You can’t manage this machine." : undefined
  const ready =
    name &&
    !nameProblem &&
    (!needsMachine || machineId) &&
    !denied &&
    (lan ? target && !hostProblem && ports : portText && !portProblem)

  const publish = useMutation({
    mutationFn: () =>
      publishService({
        name,
        kind,
        ...(needsMachine && machineId ? { machine_id: machineId } : {}),
        ...(kind === "port" ? { port, scope } : { target, ports }),
      } satisfies ServicePublish),
    onSuccess: async (service) => {
      await queryClient.invalidateQueries({ queryKey: ["services"] })
      toast.success(`${service.fqdn} published`)
      onClose()
    },
  })
  const nameTaken = publish.error instanceof ApiError && publish.error.code.startsWith("name_")
  const address = name && domain ? serviceAddress(effectiveScope, name, picked?.alias, domain) : undefined
  const reaches =
    kind === "port"
      ? portText && !portProblem && `port ${port} on ${picked?.alias ?? "the machine"}`
      : target && !hostProblem && `${target}, ${allPorts ? "all ports" : ports ? `ports ${ports}` : "some ports"}`
  const problem = denied ?? (nameTaken ? undefined : publish.isError ? <ErrorMessage error={publish.error} /> : undefined)

  return (
    <Dialog open onOpenChange={(next) => !next && !publish.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Publish a service</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (ready) publish.mutate()
          }}
        >
          <Field className="gap-1.5">
            <FieldLabel>What to publish</FieldLabel>
            <ToggleGroup
              value={[kind]}
              onValueChange={(next) => next[0] && setKind(next[0] as ServiceKind)}
              variant="outline"
              spacing={0}
              orientation="vertical"
              className="w-full"
            >
              {kinds.map((option) => (
                <ToggleGroupItem key={option.value} value={option.value} className="justify-start">
                  {option.label}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
          </Field>
          {kind === "port" && (
            <Field className="gap-1.5">
              <FieldLabel>Applies to</FieldLabel>
              <ToggleGroup
                value={[scope]}
                onValueChange={(next) => next[0] && setScope(next[0] as ServiceScope)}
                variant="outline"
                spacing={0}
              >
                {scopes.map((option) => (
                  <ToggleGroupItem key={option.value} value={option.value} disabled={option.value !== "machine" && !wide}>
                    {option.label}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              {!wide && (
                <span className="text-xs text-muted-foreground">
                  Names for all machines or at the top level need a workspace owner or admin.
                </span>
              )}
            </Field>
          )}
          {needsMachine && !machine && (
            <Field className="gap-1.5">
              <FieldLabel>Machine</FieldLabel>
              <MachinePicker value={machineId} onChange={setMachineId} />
            </Field>
          )}
          <Field data-invalid={Boolean(nameProblem) || nameTaken} className="gap-1.5">
            <FieldLabel htmlFor="service-name">Name</FieldLabel>
            <Input
              id="service-name"
              autoFocus
              placeholder={kind === "port" ? "jellyfin" : "printer"}
              value={nameText}
              onChange={(event) => setNameText(event.target.value)}
              aria-invalid={Boolean(nameProblem) || nameTaken}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
            />
            {nameProblem ? (
              <FieldError>{nameProblem}</FieldError>
            ) : (
              nameTaken && (
                <FieldError>
                  <ErrorMessage error={publish.error} />
                </FieldError>
              )
            )}
          </Field>
          {kind === "port" ? (
            <Field data-invalid={Boolean(portProblem)} className="gap-1.5">
              <FieldLabel htmlFor="service-port">Port</FieldLabel>
              <Input
                id="service-port"
                inputMode="numeric"
                placeholder="8096"
                value={portText}
                onChange={(event) => setPortText(event.target.value)}
                aria-invalid={Boolean(portProblem)}
                autoComplete="off"
                className="font-mono"
              />
              {portProblem && <FieldError>{portProblem}</FieldError>}
            </Field>
          ) : (
            <>
              <Field data-invalid={Boolean(hostProblem)} className="gap-1.5">
                <FieldLabel htmlFor="service-target">{kind === "host" ? "Host" : "Range"}</FieldLabel>
                <Input
                  id="service-target"
                  placeholder={kind === "host" ? "192.168.1.20" : "192.168.1.0/24"}
                  value={targetText}
                  onChange={(event) => setTargetText(event.target.value)}
                  aria-invalid={Boolean(hostProblem)}
                  autoComplete="off"
                  spellCheck={false}
                  className="font-mono"
                />
                {hostProblem ? (
                  <FieldError>{hostProblem}</FieldError>
                ) : (
                  kind === "subnet" && (
                    <span className="text-xs text-muted-foreground">
                      Anyone whose own network uses part of this range can’t reach it through here.
                    </span>
                  )
                )}
              </Field>
              <Field data-invalid={Boolean(portsProblem)} className="gap-1.5">
                <FieldLabel>Ports</FieldLabel>
                <ToggleGroup
                  value={[allPorts ? "all" : "some"]}
                  onValueChange={(next) => next[0] && setAllPorts(next[0] === "all")}
                  variant="outline"
                  spacing={0}
                >
                  <ToggleGroupItem value="all">All ports</ToggleGroupItem>
                  <ToggleGroupItem value="some">Some ports</ToggleGroupItem>
                </ToggleGroup>
                {!allPorts && (
                  <Input
                    aria-label="Ports"
                    placeholder="22, 80, 8000-8100"
                    value={portsText}
                    onChange={(event) => setPortsText(event.target.value)}
                    aria-invalid={Boolean(portsProblem)}
                    autoComplete="off"
                    spellCheck={false}
                    className="font-mono"
                  />
                )}
                {portsProblem && <FieldError>{portsProblem}</FieldError>}
              </Field>
            </>
          )}
          <div className="flex flex-col gap-1 border-t border-divider pt-4 text-sm">
            <span className="text-xs text-muted-foreground">Review</span>
            <span className="min-h-5 truncate font-mono text-code">{address ?? " "}</span>
            {reaches && <span className="truncate text-muted-foreground">Reaches {reaches}</span>}
            <span className="text-xs text-muted-foreground">
              Only you can reach this until an{" "}
              <Link href={sections.access.href} className="underline underline-offset-2 hover:text-foreground">
                access rule
              </Link>{" "}
              allows others.
            </span>
            {problem && <p className="text-xs text-destructive">{problem}</p>}
          </div>
          <DialogFooter>
            <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={publish.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!ready || publish.isPending}>
              {publish.isPending ? "Saving…" : "Save"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
