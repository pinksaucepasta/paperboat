"use client"

import { useCurrentMachine, useMachineLoading } from "@/components/machine-shell"
import { StatusDot } from "@/components/machine-status"
import { Section } from "@/components/section"
import { ExitNode } from "@/components/services/exit-nodes"
import { ServicesView } from "@/components/services/services-view"

/** The machine page's Services tab: what is published through it, the hosts near it, and whether it is an exit node. */
export function MachineServices() {
  const machine = useCurrentMachine()
  const loading = useMachineLoading()
  return (
    <div className="flex flex-col">
      {!loading && !machine.online && (
        <p className="mb-4 flex items-center gap-2 text-sm">
          <StatusDot online={false} letters="small" />
          {machine.alias} is offline, so its services don’t answer until it is back.
        </p>
      )}
      <ServicesView machine={machine} />
      <div className="mt-10">
        <Section title="Exit node">
          <ExitNode machine={machine} loading={loading} />
        </Section>
      </div>
    </div>
  )
}
