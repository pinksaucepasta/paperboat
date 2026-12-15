"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { toast } from "sonner"
import { queryKeys } from "@/lib/query-keys"
import { sections } from "@/lib/sections"
import { exitOffered, setExitNode } from "@/lib/services"
import type { Machine } from "@/lib/api"
import { ErrorMessage } from "@/components/error-reference"
import { useCurrentMachine } from "@/components/machine-shell"
import { SectionHeading } from "@/components/section"
import { ServicesView } from "@/components/services/services-view"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"

/** The machine page's Services tab: its services, what a scan finds, and whether it is an exit node. */
export function MachineServices() {
  const machine = useCurrentMachine()
  return (
    <div className="flex flex-col gap-8">
      <ServicesView machine={machine} />
      <ExitNode machine={machine} />
    </div>
  )
}

function ExitNode({ machine }: { machine: Machine }) {
  const queryClient = useQueryClient()
  const offered = exitOffered(machine)
  const toggle = useMutation({
    mutationFn: (next: boolean) => setExitNode(machine.id, next),
    onSuccess: (answer) => {
      queryClient.setQueryData<Machine>(queryKeys.machine(machine.id), (current) =>
        current ? ({ ...current, exit_node_offered: answer.offered } as Machine) : current,
      )
      toast.success(answer.offered ? `${machine.alias} is an exit node` : `${machine.alias} is no longer an exit node`)
    },
  })
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading title="Exit node" />
      <div className="surface flex flex-col gap-2 p-4 text-sm">
        <div className="flex items-center gap-3">
          <Switch
            id="exit-node"
            aria-label="Offer this machine as an exit node"
            checked={toggle.isPending ? toggle.variables : offered}
            disabled={!machine.can_manage || toggle.isPending}
            onCheckedChange={(next) => toggle.mutate(next)}
          />
          <Label htmlFor="exit-node" className="text-sm font-medium">
            Offer this machine as an exit node
          </Label>
        </div>
        <p className="text-muted-foreground">
          Browsers and proxy-aware apps go through this machine. Other apps use their own network. Not a kill switch.
        </p>
        <p className="text-muted-foreground">
          Who may use it is set in the{" "}
          <Link href={sections.access.href} className="underline underline-offset-2 hover:text-foreground">
            access policy
          </Link>
          .
        </p>
        {toggle.isError && (
          <p className="text-destructive">
            <ErrorMessage error={toggle.error} />
          </p>
        )}
      </div>
    </section>
  )
}
