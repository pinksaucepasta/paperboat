"use client"

import { PlusIcon } from "@phosphor-icons/react"
import { WorkspacePicker } from "@/components/workspace-picker"
import { useMutation, useQueries, useQueryClient } from "@tanstack/react-query"
import { useRouter } from "next/navigation"
import { useState } from "react"
import { toast } from "sonner"
import {
  machinesQuery,
  meQuery,
  needsSso,
  useApiQuery,
  useMachines,
  workspacesQuery,
  type Machine,
  type Workspace,
} from "@/lib/api"
import { changeTeamMachine, moveMachine, teamMachinesQuery } from "@/lib/teams"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { NativeSelect } from "@/components/native-select"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { Skeleton } from "@/components/ui/skeleton"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/*
 * Sharing one of your machines with a team, from either side: "Share" on the machine picks the team, "Share a machine you
 * already have" in a team picks the machine. Both send the same change and look the same. Sharing alone lets nobody use the
 * machine: what members can do is chosen on the team's page, which the confirmation leads to.
 */

type Target = Pick<Machine, "id" | "alias" | "shared">

/** A member of a team that approves new machines asks; owners and admins add directly. */
const needsApproval = (team: Workspace) =>
  Boolean(team.approve_new_machines) && team.role !== "owner" && team.role !== "admin"

function useShareMachine(onDone: () => void) {
  const queryClient = useQueryClient()
  const router = useRouter()
  return useMutation({
    mutationFn: ({ team, machine, move }: { team: Workspace; machine: Target; move?: boolean }) =>
      move
        ? moveMachine({ team_id: team.id }, machine.id, "transfer_to_team")
        : changeTeamMachine({ team_id: team.id }, machine.id, "share"),
    onSuccess: (updated, { team, machine, move }) => {
      void queryClient.invalidateQueries({ queryKey: ["machines"] })
      void queryClient.invalidateQueries({ queryKey: ["team", team.id] })
      const waiting = updated.machine_requests?.some((r) => r.machine_id === machine.id && r.state === "pending")
      if (waiting) toast.success(`${machine.alias} is waiting for an owner or admin of ${team.name}`)
      else
        toast.success(
          move ? `${machine.alias} moved to ${team.name}` : `${machine.alias} is shared with ${team.name}`,
          {
            action: {
              label: "Set access",
              onClick: () => router.push(`/team?team=${encodeURIComponent(team.id)}#machine-access`),
            },
          },
        )
      onDone()
    },
  })
}
type Share = ReturnType<typeof useShareMachine>

/** What sharing gives the members of `team`, under the field. */
function MembersGet({ team }: { team: Workspace | undefined }) {
  return (
    <p className="text-xs text-muted-foreground">
      {team && needsApproval(team)
        ? "An owner or admin accepts it, then chooses what members can do."
        : "After sharing, choose what its members can do."}
    </p>
  )
}

function ShareFooter({
  share,
  onCancel,
  disabled,
  move,
}: {
  share: Share
  onCancel: () => void
  disabled: boolean
  move?: boolean
}) {
  // Done counts as busy: the button keeps its word while the dialog fades out.
  const busy = share.isPending || share.isSuccess
  return (
    <>
      {share.isError && (
        <p role="alert" className="text-sm text-destructive">
          <ErrorMessage error={share.error} />
        </p>
      )}
      <DialogFooter>
        <Button type="button" variant="secondary" size="lg" onClick={onCancel}>
          Cancel
        </Button>
        <Button type="submit" size="lg" disabled={disabled || busy}>
          {move ? (busy ? "Moving…" : "Move") : busy ? "Sharing…" : "Share"}
        </Button>
      </DialogFooter>
    </>
  )
}

/** Reads where the machine stands before the dialog opens (the pointer or focus is on its button). */
export function useReadTeams() {
  const queryClient = useQueryClient()
  const teams = useApiQuery(workspacesQuery).data?.filter(
    (workspace) => workspace.kind === "team" && !needsSso(workspace),
  )
  return () => teams?.forEach((team) => void queryClient.prefetchQuery(teamMachinesQuery(team.id)))
}

/** "Share" on one of your machines. */
export function ShareMachineDialog({
  machine,
  open,
  onOpenChange,
}: {
  machine: Target
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle className="pr-8 wrap-anywhere">Share {machine.alias}</DialogTitle>
        </DialogHeader>
        <PickTeam machine={machine} onDone={() => onOpenChange(false)} />
      </DialogContent>
    </Dialog>
  )
}

function PickTeam({ machine, onDone }: { machine: Target; onDone: () => void }) {
  const queryClient = useQueryClient()
  const router = useRouter()
  const share = useShareMachine(onDone)
  const workspaces = useApiQuery(workspacesQuery)
  const teams = (workspaces.data ?? []).filter((workspace) => workspace.kind === "team")
  const reads = useQueries({
    queries: teams.map((team) => ({ ...teamMachinesQuery(team.id), enabled: !needsSso(team) })),
  })
  const [chosen, setChosen] = useState("")
  const [stopping, setStopping] = useState<Workspace>()
  const stop = useMutation({
    mutationFn: (team: Workspace) => changeTeamMachine({ team_id: team.id }, machine.id, "unshare"),
    // Read again before it settles, so the team's row goes and the team is offered in one step.
    onSuccess: async (_, team) => {
      void queryClient.invalidateQueries({ queryKey: ["machines"] })
      await queryClient.invalidateQueries({ queryKey: ["team", team.id] })
    },
  })

  if (workspaces.isError || (reads.length > 0 && reads.every((read) => read.isError)))
    return (
      <LoadError
        what="your teams"
        error={workspaces.error ?? reads[0].error}
        retry={() => Promise.all([workspaces.refetch(), ...reads.map((read) => read.refetch())])}
      />
    )

  if (workspaces.data && teams.length === 0)
    return (
      <>
        <p className="text-sm text-muted-foreground">Sharing a machine needs a team.</p>
        <DialogFooter>
          <Button
            size="lg"
            onClick={() => {
              onDone()
              router.push("/team?create=1")
            }}
          >
            <PlusIcon data-icon="inline-start" />
            Create a team
          </Button>
        </DialogFooter>
      </>
    )

  const loading = !workspaces.data || reads.some((read) => read.isLoading)
  const stands = teams.map((team, index) => {
    const read = reads[index]
    const shared = read.data?.shared.includes(machine.id) ?? false
    const waiting = !shared && (read.data?.waiting.includes(machine.id) ?? false)
    // Why the team can't be picked, after its name in the list.
    const refused = needsSso(team)
      ? "sign in with its SSO first"
      : read.data?.suspended
        ? "suspended"
        : read.isError
          ? "couldn’t load"
          : undefined
    return { team, shared, waiting, refused }
  })
  const already = loading ? [] : stands.filter((entry) => entry.shared || entry.waiting)
  const offered = stands.filter((entry) => !entry.shared && !entry.waiting)
  const open = offered.filter((entry) => !entry.refused)
  // The machine itself says whether a team has it, so the dialog opens in the shape it will have.
  const sharedRows = loading ? machine.shared : already.length > 0
  const canPick = loading ? !machine.shared || teams.length > 1 : offered.length > 0
  const team = (open.find((entry) => entry.team.id === chosen) ?? (open.length === 1 ? open[0] : undefined))?.team

  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        if (team) share.mutate({ team, machine })
      }}
    >
      {sharedRows && (
        <div className="flex flex-col gap-1">
          <span className="text-xs font-medium">Shared with</span>
          <ul className="flex max-h-56 flex-col divide-y divide-divider overflow-y-auto">
            {loading && (
              <li className="flex min-h-11 items-center justify-between">
                <Skeleton className="h-3.5 w-32" />
                <Skeleton className="h-8 w-20" />
              </li>
            )}
            {already.map(({ team, waiting }) => (
              <li key={team.id} className="flex min-h-11 items-center gap-3 text-sm">
                <span className="flex min-w-0 flex-1 flex-col">
                  <span className="truncate">{team.name}</span>
                  {waiting && (
                    <span className="text-xs text-muted-foreground">Waiting for an owner or admin to accept it</span>
                  )}
                </span>
                <Button
                  type="button"
                  variant="outline"
                  disabled={stop.isPending}
                  onClick={() => (waiting ? stop.mutate(team) : setStopping(team))}
                >
                  {waiting ? "Withdraw" : "Stop sharing"}
                </Button>
              </li>
            ))}
          </ul>
          {stop.isError && !stopping && (
            <p role="alert" className="text-sm text-destructive">
              <ErrorMessage error={stop.error} />
            </p>
          )}
        </div>
      )}
      {canPick && (
        <>
          <Field className="gap-1.5">
            <FieldLabel htmlFor="share-machine-team">Team</FieldLabel>
            {loading ? (
              <Skeleton className="h-8 w-full" />
            ) : (
              <WorkspacePicker
                id="share-machine-team"
                label="Team"
                workspaces={offered.map((entry) => entry.team)}
                value={team?.id ?? ""}
                placeholder={open.length ? "Choose a team" : "No team can take it now"}
                disabled={share.isPending}
                note={(each) => offered.find((entry) => entry.team.id === each.id)?.refused}
                unavailable={(each) => Boolean(offered.find((entry) => entry.team.id === each.id)?.refused)}
                onChange={(next) => {
                  setChosen(next)
                  share.reset()
                }}
              />
            )}
            <MembersGet team={team} />
          </Field>
          <ShareFooter share={share} onCancel={onDone} disabled={loading || !team} />
        </>
      )}
      {!canPick && (
        <DialogFooter>
          <Button type="button" variant="secondary" size="lg" onClick={onDone}>
            Done
          </Button>
        </DialogFooter>
      )}
      <ConfirmAction
        open={Boolean(stopping)}
        onOpenChange={(open) => !open && setStopping(undefined)}
        title={`Stop sharing with ${stopping?.name}?`}
        description={`Its members can no longer use ${machine.alias}, and what they were allowed to do is forgotten.`}
        action="Stop sharing"
        pending="Stopping…"
        mutation={{
          mutationFn: () => stop.mutateAsync(stopping!),
          onSuccess: () => void toast.success(`${machine.alias} is no longer shared with ${stopping!.name}`),
        }}
      />
    </form>
  )
}

/** "Share a machine you already have" in a team: yours that are not in it yet. Owners and admins can also move one. */
export function PickMachine({ team, onDone }: { team: Workspace; onDone: () => void }) {
  const [mode, setMode] = useShellState<"share" | "move">("share-machine-dialog.tsx:mode", "share")
  const [chosen, setChosen] = useShellState("share-machine-dialog.tsx:machine", "")
  const share = useShareMachine(onDone)
  const { data: me } = useApiQuery(meQuery)
  const { data: workspaces } = useApiQuery(workspacesQuery)
  const personalId = workspaces?.find((workspace) => workspace.kind === "personal")?.id
  const personal = useApiQuery({ ...machinesQuery(personalId ?? ""), enabled: Boolean(personalId) })
  const inTeam = useMachines()
  const already = new Set(inTeam.data?.map((machine) => machine.id))
  const yours = personal.data?.items.filter(
    (machine) => machine.owner_account === me?.id && !machine.owner_team_id && !already.has(machine.id),
  )
  const loading = personal.isPending || !me || inTeam.isPending

  if (personal.isError)
    return <LoadError what="your machines" error={personal.error} retry={() => personal.refetch()} />
  if (!loading && !yours?.length)
    return (
      <p className="text-sm text-muted-foreground">
        All your machines are already here. Add a new one in Personal first, then share it with {team.name}.
      </p>
    )
  const machine = yours?.find((entry) => entry.id === chosen) ?? (yours?.length === 1 ? yours[0] : undefined)
  const move = mode === "move"

  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        if (machine) share.mutate({ team, machine, move })
      }}
    >
      {(team.role === "owner" || team.role === "admin") && (
        <ToggleGroup
          value={[mode]}
          onValueChange={(value) => value[0] && setMode(value[0] as "share" | "move")}
          variant="segmented"
        >
          <ToggleGroupItem value="share">Share</ToggleGroupItem>
          <ToggleGroupItem value="move">Move</ToggleGroupItem>
        </ToggleGroup>
      )}
      <Field className="gap-1.5">
        <FieldLabel htmlFor="share-machine-machine">Machine</FieldLabel>
        {loading ? (
          <Skeleton className="h-8 w-full" />
        ) : (
          <NativeSelect
            id="share-machine-machine"
            value={machine?.id ?? ""}
            disabled={share.isPending}
            onChange={(event) => {
              setChosen(event.target.value)
              share.reset()
            }}
          >
            {!machine && (
              <option value="" disabled>
                Choose a machine
              </option>
            )}
            {yours?.map((entry) => (
              <option key={entry.id} value={entry.id}>
                {entry.online ? entry.alias : `${entry.alias} (offline)`}
              </option>
            ))}
          </NativeSelect>
        )}
        {move ? (
          <p className="text-xs text-muted-foreground">
            {team.name} owns a moved machine. Move it back to Personal from Machine access.
          </p>
        ) : (
          <MembersGet team={team} />
        )}
      </Field>
      <ShareFooter share={share} onCancel={onDone} disabled={loading || !machine} move={move} />
    </form>
  )
}
