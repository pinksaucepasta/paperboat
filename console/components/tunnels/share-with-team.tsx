"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { useApiQuery, workspacesQuery, type Workspace } from "@/lib/api"
import { attachResource } from "@/lib/teams"
import { Choice } from "@/components/choice"
import { Section, SettingRow } from "@/components/section"
import { ResourceAccess } from "@/components/tunnels/resource-access"
import { Button } from "@/components/ui/button"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/**
 * The teams you run that this preview or tunnel is shared with, with the members who may use it, and one row to
 * share it with another. Sharing alone lets nobody use it. A team-owned resource shows only its team's list.
 */
export function ShareWithTeam({
  kind,
  id,
  ownerTeam,
  attached = [],
}: {
  kind: "preview" | "tunnel"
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
      attachResource({ team_id: team.id }, kind, id, active),
    onSuccess: async (_, { team, active }) => {
      await queryClient.invalidateQueries({ queryKey: [kind, id] })
      toast.success(active ? `Shared with ${team.name}` : `No longer shared with ${team.name}`)
    },
  })
  if (inUse.length === 0 && others.length === 0) return null
  return (
    <Section title="Team">
      {inUse.map((entry) => (
        <div key={entry.id}>
          {!ownerTeam && (
            <SettingRow label={entry.name} description="Members you give access to can use it.">
              <Button
                variant="outline"
                size="sm"
                disabled={change.isPending}
                onClick={() => change.mutate({ team: entry, active: false })}
              >
                Stop sharing
              </Button>
            </SettingRow>
          )}
          <ResourceAccess kind={kind} id={id} team={entry.id} />
        </div>
      ))}
      {chosen && (
        <SettingRow
          label={
            others.length > 1 ? (
              <span className="flex min-w-0 flex-wrap items-center gap-x-1.5">
                Share with
                <Choice
                  name="share-with-team"
                  label={chosen.name}
                  value={chosen.id}
                  options={others.map((entry) => ({ value: entry.id, label: entry.name }))}
                  onChange={setTeam}
                />
              </span>
            ) : (
              `Share with ${chosen.name}`
            )
          }
          description="After sharing, choose what its members can do."
        >
          <Button
            variant="outline"
            size="sm"
            disabled={change.isPending}
            onClick={() => change.mutate({ team: chosen, active: true })}
          >
            Share
          </Button>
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
