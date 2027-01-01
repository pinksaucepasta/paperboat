"use client"

import { HoverTip } from "@/components/hover-tip"
import { ArrowRightIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { toast } from "sonner"
import {
  loadedMachines,
  meQuery,
  useApiQuery,
  useMachines,
  useWorkspace,
  type Machine,
  type Workspace,
} from "@/lib/api"
import { isPhone } from "@/lib/phones"
import { allowRuleHref } from "@/lib/policy-rule"
import { exitNodeChanged, mayOfferExit, setExitNode } from "@/lib/services"
import { CommandBlock } from "@/components/command-block"
import { ConfirmAction } from "@/components/list-toolbar"
import { StatusDot, WithDot } from "@/components/status-dot"
import { PanelSection } from "@/components/panel-section"
import { Segmented } from "@/components/services/service-types"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { SheetHeader, SheetTitle } from "@/components/sheet"

/**
 * The workspace's exit nodes, online first. `live` reads every machine and keeps doing so; without it, or until that
 * answers, the lists already in this browser say it (the Machines page's first page of them comes with its HTML).
 */
export function useExitNodes(live: boolean) {
  const client = useQueryClient()
  const ws = useWorkspace()?.id
  const machines = useMachines(30_000, live)
  const known = machines.data ?? (ws ? loadedMachines(client, ws) : [])
  const offered = new Map(
    known.filter((machine) => machine.exit_node_offered && !isPhone(machine)).map((machine) => [machine.id, machine]),
  )
  return {
    items: [...offered.values()].sort((a, b) => Number(b.online) - Number(a.online) || a.alias.localeCompare(b.alias)),
    error: machines.data ? null : machines.error,
    refetch: machines.refetch,
  }
}

/** What a computer runs to browse through the machine. */
export const exitCommand = (machine: Machine, workspace: Workspace | undefined) =>
  `pb exit use ${machine.alias}${workspace?.kind === "team" ? ` --workspace ${workspace.id}` : ""}`

/** What to choose, one after the other: an arrow icon between them on screen, "then" for a screen reader. */
const Steps = ({ of }: { of: string[] }) => (
  <span className="flex flex-wrap items-center gap-x-1.5">
    {of.map((step, index) => (
      <span key={step} className="flex items-center gap-1.5">
        {index > 0 && (
          <>
            <ArrowRightIcon aria-hidden className="size-[1em] shrink-0 text-muted-foreground" />
            <span className="sr-only">, then </span>
          </>
        )}
        <span>{step}</span>
      </span>
    ))}
  </span>
)

/** An exit node, opened from its row: how to use it, who may, and the way to stop offering it. */
export function ExitNodePanel({ machine, onStopped }: { machine: Machine; onStopped: () => void }) {
  const workspace = useWorkspace()
  const me = useApiQuery(meQuery).data
  const team = workspace?.kind === "team"
  const admin = workspace?.role === "owner" || workspace?.role === "admin"
  const [from, setFrom] = useState<"computer" | "phone">("computer")
  const [stopping, setStopping] = useState(false)
  return (
    <>
      <SheetHeader className="gap-1 border-b border-divider p-6 pr-14">
        <SheetTitle className="flex min-w-0 items-center text-base">
          <WithDot
            dot={
              <HoverTip label={machine.online ? "Online" : "Offline"} content={<StatusDot online={machine.online} />} />
            }
          >
            <span className="truncate">{machine.alias}</span>
          </WithDot>
        </SheetTitle>
        <p className="text-sm text-muted-foreground">Exit node</p>
      </SheetHeader>
      <div className="flex flex-col gap-8 overflow-y-auto p-6 text-sm">
        <PanelSection
          title="Use it from"
          info={
            <>
              <span>Computer: browsers and apps that use the system proxy. App: every app.</span>
              <span>If {machine.alias} goes offline, that traffic stops.</span>
            </>
          }
        >
          <Segmented
            label="Use it from"
            value={from}
            options={{ computer: "Computer", phone: "App" }}
            onChange={setFrom}
          />
          {from === "computer" ? (
            <dl className="grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-4 gap-y-2">
              <dt className="text-muted-foreground">On</dt>
              <dd>
                <CommandBlock command={exitCommand(machine, workspace)} label="Copy the command to use it" />
              </dd>
              <dd className="col-start-2 text-xs text-muted-foreground">
                It prints the SOCKS5 address, for apps that ignore the system proxy.
              </dd>
              <dt className="text-muted-foreground">Off</dt>
              <dd>
                <CommandBlock command="pb exit off" label="Copy the command to stop using it" />
              </dd>
            </dl>
          ) : (
            <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-2">
              <dt className="text-muted-foreground">On</dt>
              <dd>
                <Steps of={["Paperboat app", "VPN on", "Exit node", machine.alias]} />
              </dd>
              <dt className="text-muted-foreground">Off</dt>
              <dd>
                <Steps of={["Exit node", "None"]} />
              </dd>
            </dl>
          )}
        </PanelSection>
        <PanelSection title="Who can use it">
          <div className="flex items-center justify-between gap-4">
            <p className="text-muted-foreground">
              {team ? "Its owner, and whoever an access rule allows" : "Only you"}
            </p>
            {team && admin && (
              <Button
                variant="outline"
                size="lg"
                render={<Link href={allowRuleHref(workspace.id, "exit_node", `machine:${machine.alias}`)} />}
                nativeButton={false}
              >
                Allow others
              </Button>
            )}
          </div>
        </PanelSection>
        {mayOfferExit(machine, me) && (
          <DangerButton className="self-start" onClick={() => setStopping(true)}>
            Stop offering
          </DangerButton>
        )}
      </div>
      <StopOffering machine={machine} open={stopping} onOpenChange={setStopping} onStopped={onStopped} />
    </>
  )
}

export function StopOffering({
  machine,
  open,
  onOpenChange,
  onStopped,
}: {
  machine: Machine
  open: boolean
  onOpenChange: (open: boolean) => void
  onStopped?: () => void
}) {
  const queryClient = useQueryClient()
  const ws = useWorkspace()?.id ?? ""
  return (
    <ConfirmAction
      open={open}
      onOpenChange={onOpenChange}
      title={`Stop offering ${machine.alias} as an exit node?`}
      description="Whoever browses through it has no internet until they turn it off."
      action="Stop offering"
      pending="Stopping…"
      mutation={{
        mutationFn: () => setExitNode(ws, machine.id, false),
        onSuccess: ({ offered }) => {
          onStopped?.()
          exitNodeChanged(queryClient, ws, machine.id, offered)
          toast.success(`${machine.alias} is no longer an exit node`)
        },
      }}
    />
  )
}
