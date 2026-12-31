"use client"

import { FileArrowUpIcon, KeyIcon, LockSimpleIcon, PlusIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useDeferredValue, useMemo } from "react"
import { useApiQuery, useWorkspace, type Machine, type Workspace } from "@/lib/api"
import { lockVault } from "@/lib/envvault/crypto"
import { byName, loadVariables, usedOn } from "@/lib/envvault/places"
import { placesMissingOn, sendKeys } from "@/lib/envvault/vault"
import { EnvDialogs, type EnvDialog } from "@/components/environment/env-dialogs"
import { EnvGate } from "@/components/environment/env-gate"
import { usePlaceLabel, useTeamVariables } from "@/components/environment/env-place"
import { EnvTable, type Row } from "@/components/environment/env-table"
import { ErrorMessage } from "@/components/error-reference"
import { useListScope } from "@/components/list-scope"
import { ListToolbar } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/button"
import { ListOrEmpty } from "@/components/list-or-empty"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { useLastCount } from "@/lib/last-count"
import { useShellState } from "@/lib/use-shell-state"

/**
 * One list of every variable in the workspace and what each is set for. With a machine (its tab, or picked in the
 * header) it is what that machine gets: each name once, with the value that wins there.
 */
export function Variables({ machine: tabMachine }: { machine?: Machine }) {
  const workspace = useWorkspace()
  const { scope: machineId, machine } = useListScope(tabMachine)
  return (
    <EnvGate>
      {workspace && (
        <VariableList
          key={`${workspace.id} ${machineId ?? ""}`}
          workspace={workspace}
          machineId={machineId}
          machine={machine}
        />
      )}
    </EnvGate>
  )
}

function VariableList({
  workspace,
  machineId,
  machine,
}: {
  workspace: Workspace
  machineId: string | null
  machine?: Machine
}) {
  const team = useTeamVariables()
  const list = useApiQuery({
    queryKey: ["env-names", workspace.id],
    queryFn: ({ signal }) => loadVariables(workspace.id, workspace.kind === "team", signal),
  })
  const [search, setSearch] = useShellState("environment/env-variables.tsx:search", "")
  const [dialog, setDialog] = useShellState<EnvDialog | null>("environment/env-variables.tsx:dialog", null)
  const canWriteTeam = team?.canWrite
  const { rows, items } = useMemo(() => {
    const variables = [...(list.data?.variables ?? [])].sort(byName)
    const readOnly = (kind: string) => kind === "team" && !canWriteTeam
    const all: Row[] = variables.map((variable, index) => ({
      name: variable.name,
      place: variable.scope,
      record: variable.record,
      repeated: variables[index - 1]?.name === variable.name,
      readOnly: readOnly(variable.scope.kind),
    }))
    if (!machineId) return { rows: all, items: all }
    const used: Row[] = usedOn(machineId, variables).map(({ variable, replaces }) => ({
      name: variable.name,
      place: variable.scope,
      record: variable.record,
      replaces: replaces.map((other) => other.scope),
      readOnly: readOnly(variable.scope.kind),
    }))
    return { rows: used, items: all }
  }, [list.data, machineId, canWriteTeam])
  const label = usePlaceLabel(rows.map((row) => row.place))
  const lastRows = useLastCount(`environment:${workspace.id}:${machineId ?? ""}`, list.data && rows.length)
  const query = useDeferredValue(search.trim().toLowerCase())
  const shown = query
    ? rows.filter((row) => row.name.toLowerCase().includes(query) || label(row.place).toLowerCase().includes(query))
    : rows
  const lock = (
    <Button variant="secondary" size="lg" className="text-muted-foreground" onClick={lockVault}>
      <LockSimpleIcon data-icon="inline-start" />
      Lock
    </Button>
  )
  const add = () => setDialog({ kind: "add", machine: machineId ?? undefined })
  const actions = (
    <>
      <Button
        variant="outline"
        size="lg"
        onClick={() => setDialog({ kind: "import", machine: machineId ?? undefined })}
      >
        <FileArrowUpIcon data-icon="inline-start" />
        Import .env
      </Button>
      <Button size="lg" onClick={add}>
        <PlusIcon data-icon="inline-start" />
        Add variable
      </Button>
    </>
  )
  // cmd's `set NAME` prints it; everywhere else printenv does.
  const windows = machine?.platform.toLowerCase() === "windows"
  const table = (
    <>
      <ListToolbar search={{ value: search, onChange: setSearch, placeholder: "Search variables" }}>
        {lock}
        {actions}
      </ListToolbar>
      <EnvTable
        rows={list.data && shown}
        label={label}
        showCommand={(name) => (windows ? `pb env run -- cmd /c set ${name}` : `pb env run -- printenv ${name}`)}
        empty={`No variables match “${search.trim()}”.`}
        skeletonRows={lastRows}
        onOpen={setDialog}
      />
    </>
  )
  return (
    <section className="flex flex-col gap-3" data-variables>
      {list.isError && !list.data ? (
        <LoadError what="your variables" error={list.error} retry={() => list.refetch()} instead={table} />
      ) : (
        <ListOrEmpty
          isEmpty={list.data && rows.length === 0}
          empty={
            <Empty className="py-16">
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <KeyIcon />
                </EmptyMedia>
                <EmptyTitle>{machineId ? "No variables on this machine" : "No variables yet"}</EmptyTitle>
                <EmptyDescription>Set one for {team && "your team, "}all your machines or just one.</EmptyDescription>
              </EmptyHeader>
              <div className="flex flex-wrap justify-center gap-2">
                {lock}
                {actions}
              </div>
            </Empty>
          }
        >
          {table}
        </ListOrEmpty>
      )}
      {list.data?.teamKeyMissing && (
        <p className="text-sm text-muted-foreground">
          {list.data.keyError ? (
            <ErrorMessage error={list.data.keyError} />
          ) : (
            `${workspace.name} has variables you can’t open yet. Ask an owner or admin to give you access.`
          )}
        </p>
      )}
      {machineId && list.data && rows.length > 0 && <Waiting workspace={workspace.id} machineId={machineId} />}
      <EnvDialogs dialog={dialog} items={items} label={label} onOpen={setDialog} onClose={() => setDialog(null)} />
    </section>
  )
}

/** A machine added after its variables were set has no key to them until someone who does sends it. */
function Waiting({ workspace, machineId }: { workspace: string; machineId: string }) {
  const client = useQueryClient()
  const key = ["env-waiting", workspace, machineId]
  const missing = useApiQuery({ queryKey: key, queryFn: ({ signal }) => placesMissingOn(machineId, workspace, signal) })
  const send = useMutation({
    mutationFn: () => sendKeys(missing.data!),
    onSettled: () => client.invalidateQueries({ queryKey: key }),
  })
  if (!missing.data?.length) return null
  return (
    <div className="flex flex-wrap items-center gap-3 surface rounded-lg p-4 text-sm" data-env-waiting>
      <span className="min-w-0 flex-1">This machine hasn’t been given all of these yet.</span>
      <Button variant="outline" size="lg" disabled={send.isPending} onClick={() => send.mutate()}>
        {send.isPending ? "Sending…" : "Send them"}
      </Button>
      {send.isError && (
        <p className="w-full text-destructive">
          <ErrorMessage error={send.error} />
        </p>
      )}
    </div>
  )
}
