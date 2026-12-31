"use client"

import { useCount } from "@/lib/last-count"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { useApiQuery, workspacesQuery, type Workspace } from "@/lib/api"
import { attachResource } from "@/lib/teams"
import { WorkspacePicker } from "@/components/workspace-picker"
import { Section, SettingRow } from "@/components/section"
import { ResourceAccess } from "@/components/tunnels/resource-access"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/**
 * The teams you run that this tunnel is shared with, with the members who may use it, and one row to
 * share it with another. Sharing alone lets nobody use it. A team-owned resource shows only its team's list.
 */
export function ShareWithTeam({
  id,
  ownerTeam,
  attached = [],
}: {
  id: string
  ownerTeam?: string
  /** `attached_team_ids` of the resource. */
  attached?: string[]
}) {
  const queryClient = useQueryClient()
  const teams = (useApiQuery(workspacesQuery).data ?? []).filter(
    (workspace) => workspace.kind === "team" && (workspace.role === "owner" || workspace.role === "admin"),
  )
  const inUse = teams.filter((team) => (ownerTeam ? team.id === ownerTeam : attached.includes(team.id)))
  const others = ownerTeam ? [] : teams.filter((team) => !inUse.includes(team))
  const [team, setTeam] = useShellState("tunnels/share-with-team.tsx:team", "")
  const chosen = others.find((entry) => entry.id === team) ?? others[0]
  const change = useMutation({
    mutationFn: ({ team, active }: { team: Workspace; active: boolean }) =>
      attachResource({ team_id: team.id }, id, active),
    onSuccess: async (_, { team, active }) => {
      await queryClient.invalidateQueries({ queryKey: ["tunnel", id] })
      toast.success(active ? `Shared with ${team.name}` : `No longer shared with ${team.name}`)
    },
  })
  const shows = inUse.length > 0 || others.length > 0
  useCount("teams", Number(shows)) // for the page before it knows its tunnel
  if (!shows) return null
  return (
    <Section title="Team">
      {inUse.map((entry) => (
        <div key={entry.id}>
          {!ownerTeam && (
            <SettingRow label={entry.name} description="Members you give access to can use it.">
              <DangerButton disabled={change.isPending} onClick={() => change.mutate({ team: entry, active: false })}>
                Stop sharing
              </DangerButton>
            </SettingRow>
          )}
          <ResourceAccess id={id} team={entry.id} />
        </div>
      ))}
      {chosen && (
        <SettingRow
          label={others.length > 1 ? "Share with a team" : `Share with ${chosen.name}`}
          stack={others.length > 1}
          description="After sharing, choose what its members can do."
        >
          <div className="flex items-center gap-2">
            {others.length > 1 && (
              <div className="min-w-0 flex-1 sm:w-56">
                <WorkspacePicker
                  id="share-with-team"
                  label="Share with a team"
                  workspaces={others}
                  value={chosen.id}
                  note={() => undefined}
                  onChange={setTeam}
                />
              </div>
            )}
            <Button
              variant="outline"
              disabled={change.isPending}
              onClick={() => change.mutate({ team: chosen, active: true })}
            >
              Share
            </Button>
          </div>
        </SettingRow>
      )}
      {change.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={change.error} />
        </p>
      )}
    </Section>
  )
}
