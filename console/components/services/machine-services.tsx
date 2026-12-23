"use client"

import { useCurrentMachine, useMachineLoading } from "@/components/machine-shell"
import { StatusDot } from "@/components/machine-status"
import { ServicesView } from "@/components/services/services-view"

/** The machine page's Services tab: what is published through it, and itself when it is an exit node. */
export function MachineServices() {
  const machine = useCurrentMachine()
  const loading = useMachineLoading()
  return (
    <div className="flex flex-col">
      {!loading && !machine.online && (
        <p className="mb-4 flex items-center gap-2 text-sm">
          <StatusDot online={false} letters="small" />
          {machine.alias} is offline. Its services answer once it is back.
        </p>
      )}
      <ServicesView machine={machine} />
    </div>
  )
}
