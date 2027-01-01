"use client"

import { CaretRightIcon, PlusIcon } from "@phosphor-icons/react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { meQuery, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import {
  configRepositoryChoicesQuery,
  configRuleQuery,
  directionLabels,
  startConfigSync,
  type ConfigEnvironment,
} from "@/lib/config-sync"
import { CommandBlock } from "@/components/command-block"
import { ConnectDialog } from "@/components/config/repositories"
import { SyncTerms } from "@/components/config/sync-terms"
import { LoadError } from "@/components/load-error"
import { SimpleSelect } from "@/components/select"
import { SettingRow } from "@/components/section"
import { Button } from "@/components/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { TextSkeleton } from "@/components/skeletons"
import { useCount } from "@/lib/last-count"
import { Skeleton } from "@/components/ui/skeleton"

const directions = ["bidirectional", "pull_only", "push_only"]
// Select items use a non-empty value for the default ("policy rule" / "From the config file") choice.
const defaultChoice = "__default__"

/** A repository's name as one word of a command. */
const shellWord = (name: string) => (/^[\w./-]+$/.test(name) ? name : `'${name.replaceAll("'", `'\\''`)}'`)

/** The command that applies config sync, run on the machine itself. */
export function ApplyCommand({ machine, repository }: { machine: string; repository?: string }) {
  return (
    <div className="flex w-full min-w-0 flex-col gap-2 text-left">
      <p className="truncate text-sm font-medium" title={`Run this on ${machine}`}>
        Run this on {machine}
      </p>
      <CommandBlock command={`pb config sync apply${repository ? ` --repository ${shellWord(repository)}` : ""}`} />
    </div>
  )
}

/** Config sync is set up by the machine's owner: repositories and `pb` there are theirs. */
export function useOwnMachine(machine?: Machine) {
  const me = useApiQuery(meQuery).data
  return !(me && machine?.owner_account && machine.owner_account !== me.id)
}

/** That form while it loads. */
export function LoadingStartSync({ syncing }: { syncing?: boolean }) {
  const problem = useCount("sync-problem", undefined) > 0
  return (
    <div inert className="flex w-full flex-col gap-3 text-left">
      <div className={syncing ? undefined : "border-t border-divider"}>
        {["Repository", "Direction"].map((label) => (
          <SettingRow key={label} label={label}>
            <Skeleton className="h-8 w-48 sm:w-64" />
          </SettingRow>
        ))}
      </div>
      {problem && <TextSkeleton className="w-80" />}
      <Button size="lg" className="self-start">
        {syncing ? "Review and change" : "Review and start"}
      </Button>
      <span className="flex items-center gap-1.5 text-sm text-muted-foreground">
        <CaretRightIcon className="size-3.5" aria-hidden />
        Use the command instead
      </span>
    </div>
  )
}

/** Why it can't start now; the form loads with a line for it the next time. */
function Problem({ children }: { children?: string }) {
  useCount("sync-problem", Number(Boolean(children)))
  return children && <p className="text-sm text-muted-foreground">{children}</p>
}

/**
 * Starts config sync on a machine, or changes its repository or direction (`environment` syncs already). The machine works
 * its files out with its own config file, so it has to be online.
 */
export function StartSync({
  machine,
  environment,
  onDone,
}: {
  machine: Machine
  environment?: ConfigEnvironment
  onDone?: () => void
}) {
  const workspace = useWorkspace()?.id ?? "personal"
  const queryClient = useQueryClient()
  const mine = useOwnMachine(machine)
  const rule = useQuery(configRuleQuery(machine.id, workspace))
  const repositories = useApiQuery(configRepositoryChoicesQuery)
  const syncing = Boolean(environment?.repository_name)
  const [chosen, setChosen] = useState<string>()
  const [direction, setDirection] = useState(
    syncing && directions.includes(environment?.mode ?? "") ? environment!.mode! : "",
  )
  const [connecting, setConnecting] = useState(false)
  const [reading, setReading] = useState(false)
  if (!mine)
    return <p className="text-sm text-muted-foreground">Its owner starts config sync from their own account.</p>
  if (rule.isPending || repositories.isPending) return <LoadingStartSync syncing={syncing} />
  if (rule.isError) return <LoadError what="the policy rule" error={rule.error} retry={() => rule.refetch()} />
  if (!repositories.data)
    return <LoadError what="repositories" error={repositories.error} retry={() => repositories.refetch()} />
  const matched = rule.data.matched
  // The empty value is the policy rule's repository.
  const items = matched && !rule.data.allow_other_repository ? [] : [...(repositories.data.items ?? [])]
  // The machine's own repository stays the choice also when the list ends before it.
  if (syncing && environment?.source !== "tag_rule" && (!matched || rule.data.allow_other_repository))
    if (environment?.repository_id && !items.some((item) => item.id === environment.repository_id))
      items.unshift({
        id: environment.repository_id,
        provider: "",
        external_ref: environment.repository_id,
        display_name: environment.repository_name ?? "",
        state: "active",
        team_id: environment.adopted_team_id,
      })
  if (!matched && !items.length)
    return (
      <>
        <Button variant="default" size="lg" className="self-start" onClick={() => setConnecting(true)}>
          <PlusIcon data-icon="inline-start" />
          Connect a repository
        </Button>
        {connecting && <ConnectDialog onClose={() => setConnecting(false)} />}
      </>
    )
  const current = environment?.source === "tag_rule" ? "" : environment?.repository_id
  const wanted = chosen ?? current
  const selected = items.find((item) => item.id === wanted) ?? (matched ? undefined : items[0])
  const readOnly = selected ? Boolean(selected.team_id) : rule.data.read_only
  const unconnected = !selected && rule.data.state === "connect_on_apply"
  const name = selected?.display_name
  const problem = !machine.online
    ? `${machine.alias} is offline. Bring it online first: nothing is kept for later.`
    : unconnected
      ? "Connect the policy rule’s repository first."
      : !selected && rule.data.state === "not_connected"
        ? "The policy rule’s repository isn’t connected."
        : undefined
  return (
    <div className="flex w-full flex-col gap-3 text-left">
      <div className={syncing ? undefined : "border-t border-divider"}>
        <SettingRow label="Repository" htmlFor="sync-repository">
          <SimpleSelect
            id="sync-repository"
            className="w-48 sm:w-64"
            value={selected?.id || defaultChoice}
            disabled={!machine.online}
            onValueChange={(value) => setChosen(value === defaultChoice ? "" : value)}
            options={[
              ...(matched ? [{ value: defaultChoice, label: `${rule.data.repository} (policy rule)` }] : []),
              ...items.map((item) => ({ value: item.id, label: item.display_name || item.external_ref })),
            ]}
          />
        </SettingRow>
        <SettingRow label="Direction" htmlFor="sync-direction">
          <SimpleSelect
            id="sync-direction"
            className="w-48 sm:w-64"
            value={(readOnly ? "pull_only" : direction) || defaultChoice}
            disabled={!machine.online || readOnly}
            onValueChange={(value) => setDirection(value === defaultChoice ? "" : value)}
            options={[
              ...(!syncing || !direction ? [{ value: defaultChoice, label: "From the config file" }] : []),
              ...directions.map((mode) => ({ value: mode, label: directionLabels[mode] })),
            ]}
          />
        </SettingRow>
      </div>
      <Problem>{problem}</Problem>
      <div className="flex gap-2">
        <Button variant="default" size="lg" disabled={Boolean(problem)} onClick={() => setReading(true)}>
          {syncing ? "Review and change" : "Review and start"}
        </Button>
        {onDone && (
          <Button variant="outline" size="lg" onClick={onDone}>
            Cancel
          </Button>
        )}
      </div>
      <Collapsible className="group text-sm text-muted-foreground">
        <CollapsibleTrigger className="flex cursor-pointer items-center gap-1.5 rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring/30">
          <CaretRightIcon className="size-3.5 group-data-open:rotate-90" aria-hidden />
          Use the command instead
        </CollapsibleTrigger>
        <CollapsibleContent className="mt-2 text-foreground">
          <ApplyCommand machine={machine.alias} repository={name} />
        </CollapsibleContent>
      </Collapsible>
      {reading && (
        <SyncTerms
          machineId={machine.id}
          alias={machine.alias}
          repository={
            selected ? selected.display_name || selected.external_ref : matched ? rule.data.repository : undefined
          }
          repositoryId={selected ? selected.id : rule.data.repository_id}
          repositoryBranch={selected ? undefined : rule.data.branch}
          currentRepository={environment?.repository_name}
          mode={readOnly ? undefined : direction || undefined}
          action={syncing ? "Accept and change" : "Accept and start"}
          pending={syncing ? "Changing…" : "Starting…"}
          accept={(warningRevision) =>
            startConfigSync(machine.id, {
              repository_id: selected?.id,
              mode: (readOnly ? "pull_only" : direction) || undefined,
              warning_revision: warningRevision,
              expected_version: environment?.assignment_version ?? 0,
            })
          }
          onClose={() => setReading(false)}
          onDone={() => {
            void queryClient.invalidateQueries({ queryKey: ["config-sync"] })
            onDone?.()
          }}
        />
      )}
    </div>
  )
}
