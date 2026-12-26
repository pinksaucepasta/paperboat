"use client"

import { PlusIcon } from "@phosphor-icons/react"
import { useQuery } from "@tanstack/react-query"
import { useState } from "react"
import { meQuery, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { configRepositoriesQuery, configRuleQuery } from "@/lib/config-sync"
import { CommandBlock } from "@/components/command-block"
import { ConnectDialog } from "@/components/config/repositories"
import { LoadError } from "@/components/load-error"
import { NativeSelect } from "@/components/native-select"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"

/** The command that applies config sync, run on the machine itself. */
export function ApplyCommand({ machine, repository }: { machine: string; repository?: string }) {
  return (
    <div className="flex w-full min-w-0 flex-col gap-2 text-left">
      <p className="truncate text-sm font-medium" title={`Run this on ${machine}`}>
        Run this on {machine}
      </p>
      <CommandBlock command={`pb config sync apply${repository ? ` --repository ${repository}` : ""}`} />
    </div>
  )
}

/** Config sync is set up by the machine's owner: repositories and `pb` there are theirs. */
export function useOwnMachine(machine?: Machine) {
  const me = useApiQuery(meQuery).data
  return !(me && machine?.owner_account && machine.owner_account !== me.id)
}

/** The one command that starts syncing on a machine, with its repository filled in. */
export function StartSync({ machine }: { machine: Machine }) {
  const workspace = useWorkspace()?.id ?? "personal"
  const mine = useOwnMachine(machine)
  const rule = useQuery(configRuleQuery(machine.id, workspace))
  const repositories = useApiQuery(configRepositoriesQuery(1))
  const [chosen, setChosen] = useState("")
  const [connecting, setConnecting] = useState(false)
  if (!mine)
    return <p className="text-sm text-muted-foreground">Its owner starts config sync from their own account.</p>
  if (rule.isPending || repositories.isPending) return <Skeleton className="h-10 w-full" />
  if (rule.data?.matched) return <ApplyCommand machine={machine.alias} />
  if (!repositories.data)
    return <LoadError what="repositories" error={repositories.error} retry={() => repositories.refetch()} />
  const items = repositories.data.items ?? []
  const selected = items.find((item) => item.id === chosen) ?? items[0]
  if (!selected)
    return (
      <>
        <Button variant="default" size="lg" onClick={() => setConnecting(true)}>
          <PlusIcon data-icon="inline-start" />
          Connect a repository
        </Button>
        {connecting && <ConnectDialog onClose={() => setConnecting(false)} />}
      </>
    )
  // By name where the shell takes it as it is, else by ID; pb resolves either.
  const name = /^[\w./-]+$/.test(selected.display_name ?? "") ? selected.display_name : selected.id
  return (
    <div className="flex w-full flex-col gap-2">
      {items.length > 1 && (
        <NativeSelect aria-label="Repository" value={selected.id} onChange={(event) => setChosen(event.target.value)}>
          {items.map((item) => (
            <option key={item.id} value={item.id}>
              {item.display_name || item.external_ref}
            </option>
          ))}
        </NativeSelect>
      )}
      <ApplyCommand machine={machine.alias} repository={name} />
    </div>
  )
}
