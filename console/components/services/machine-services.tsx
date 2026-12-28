"use client"

import { useCurrentMachine, useMachineLoading } from "@/components/machine-shell"
import { StatusDot, WithDot } from "@/components/status-dot"
import { ServicesView } from "@/components/services/services-view"

/** The machine page's Services tab: what is published through it, and itself when it is an exit node. */
export function MachineServices() {
  const machine = useCurrentMachine()
  const loading = useMachineLoading()
  return (
    <div className="flex flex-col">
      {!loading && !machine.online && (
        <p className="mb-4 text-sm">
          <WithDot before dot={<StatusDot online={false} />}>
            <span>{machine.alias} is offline. Its services answer once it is back.</span>
          </WithDot>
        </p>
      )}
      <ServicesView machine={machine} />
    </div>
  )
}
