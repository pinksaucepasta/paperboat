"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useWorkspace, type Machine } from "@/lib/api"
import { allowRuleHref } from "@/lib/policy-rule"
import { queryKeys } from "@/lib/query-keys"
import { setExitNode } from "@/lib/services"
import { CommandBlock } from "@/components/add-machine-dialog"
import { ErrorMessage } from "@/components/error-reference"
import { useCurrentMachine, useMachineLoading } from "@/components/machine-shell"
import { StatusDot } from "@/components/machine-status"
import { Section, SettingRow } from "@/components/section"
import { ServicesView } from "@/components/services/services-view"
import { Button } from "@/components/ui/button"
import { Switch } from "@/components/ui/switch"

/** The machine page's Services tab: what is published through it, the hosts near it, and whether it is an exit node. */
export function MachineServices() {
  const machine = useCurrentMachine()
  const loading = useMachineLoading()
  return (
    <div className="flex flex-col">
      {!loading && !machine.online && (
        <p className="mb-4 flex items-center gap-2 text-sm">
          <StatusDot online={false} />
          {machine.alias} is offline, so its services don’t answer until it is back.
        </p>
      )}
      <ServicesView machine={machine} />
      <div className="mt-10">
        <ExitNode machine={machine} loading={loading} />
      </div>
    </div>
  )
}

function ExitNode({ machine, loading }: { machine: Machine; loading: boolean }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const admin = workspace?.role === "owner" || workspace?.role === "admin"
  const toggle = useMutation({
    mutationFn: (next: boolean) => setExitNode(machine.id, next),
    onSuccess: ({ offered }) =>
      queryClient.setQueryData<Machine>(queryKeys.machine(machine.id), (current) =>
        current ? { ...current, exit_node_offered: offered } : current,
      ),
  })
  const offered = toggle.isPending ? toggle.variables : machine.exit_node_offered === true
  return (
    <Section title="Exit node">
      <SettingRow
        label="Offer this machine as an exit node"
        htmlFor="exit-node"
        description="Web browsing, and apps that use the system proxy, can go out to the internet through it. Other apps can’t."
      >
        <Switch
          id="exit-node"
          aria-label="Offer this machine as an exit node"
          checked={offered}
          disabled={loading || !machine.can_manage || toggle.isPending}
          onCheckedChange={(next) => toggle.mutate(next)}
        />
      </SettingRow>
      {toggle.isError && (
        <p className="py-3 text-sm text-destructive">
          <ErrorMessage error={toggle.error} />
        </p>
      )}
      {offered && !loading && (
        <div className="flex flex-col gap-3 py-4 text-sm">
          <p className="text-muted-foreground">Run this on the computer that should use it.</p>
          <CommandBlock command={`pb exit use ${machine.alias}`} />
          {workspace?.kind === "team" && (
            <div className="flex items-center justify-between gap-4">
              <p className="text-muted-foreground">Only people an access rule allows can use it.</p>
              {admin && (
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
          )}
        </div>
      )}
    </Section>
  )
}
