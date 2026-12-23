"use client"

import { useMachine, useMachines, type Machine } from "@/lib/api"
import { useUrlValue } from "@/components/list-toolbar"
import { Skeleton } from "@/components/ui/skeleton"

/**
 * The machine a list is narrowed to: the machine page's own tab, or the machine picked in the
 * section header (`?machine=`). `machine` is undefined while the machines load or for a machine
 * outside this workspace; `scope` still filters by its ID.
 */
export function useListScope(tabMachine?: Machine) {
  const picked = useUrlValue("machine")
  const found = useMachine(tabMachine ? null : picked).data
  return { scope: tabMachine?.id ?? picked, machine: tabMachine ?? found }
}

/** Names the machine of a row that carries only its id (tunnels, previews); a placeholder until the machines are in. */
export function useMachineAlias() {
  const machines = useMachines()
  return function aliasOf(id: string): React.ReactNode {
    if (machines.isPending) return <Skeleton className="inline-block h-2.5 w-16 align-middle" />
    return machines.data?.find((entry) => entry.id === id)?.alias
  }
}
