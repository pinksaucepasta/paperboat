"use client"

import { UserIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { grantMachine, machineCapabilities, moveMachine, teamQuery, type Team } from "@/lib/teams"
import { NativeSelect } from "@/components/native-select"
import { ConfirmAction } from "@/components/list-toolbar"
import { ListHead, ListRow, ListTable } from "@/components/list-table"
import { RowMenus } from "@/components/row-menus"
import { Section } from "@/components/section"
import { Button } from "@/components/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { ErrorMessage } from "@/components/error-reference"
import { Label } from "@/components/label"

type Grant = NonNullable<Team["machine_grants"]>[number]
type Audience = { account: string }

const everyone: Audience = { account: "" }

/** The grant for one audience: the whole team (`account` empty) or one member. */
function grantFor(team: Team, machineId: string, audience: Audience): Grant | undefined {
  return team.machine_grants?.find(
    (grant) =>
      grant.machine_id === machineId &&
      (audience.account
        ? grant.audience === "selected_member" && grant.account_id === audience.account
        : grant.audience === "all_members"),
  )
}

function grantedLabels(grant: Grant | undefined) {
  if (!grant?.active) return []
  return machineCapabilities.filter((c) => grant.capabilities.includes(c.id)).map((c) => c.label)
}

/**
 * What members may do on the team's machines. Owners and admins (and a machine's owner) choose, per
 * machine, the actions the whole team or one member may use; nothing is allowed until it is granted.
 */
export function MachineAccess({
  team,
  admin,
  accountId,
  names,
}: {
  team: Team
  admin: boolean
  accountId: string | undefined
  names: Map<string, string>
}) {
  const queryClient = useQueryClient()
  const [editing, setEditing] = useState<string | null>(null)
  const [moving, setMoving] = useState<string | null>(null)
  const machines = (team.machines ?? []).filter((m) => m.active && (admin || m.owner_account === accountId))
  if (!machines.length) return null
  const machine = machines.find((m) => m.machine_id === editing)
  return (
    <Section
      title="Machine access"
      info={{
        title: "Who can use a machine",
        body: "A machine in the team is not usable by members until you grant it. Grant the whole team, or one member, only what they need.",
      }}
    >
      <ListTable data-machine-access>
        <colgroup>
          <col className="w-1/2" />
          <col />
          <col className="w-12" />
        </colgroup>
        <ListHead>
          <th>Machine</th>
          <th>Who has access</th>
          <th aria-label="Actions" />
        </ListHead>
        <tbody className="divide-y divide-divider border-b border-divider">
          {machines.map((m) => {
            const whole = grantedLabels(grantFor(team, m.machine_id, everyone)).length > 0
            const people = (team.machine_grants ?? []).filter(
              (g) => g.machine_id === m.machine_id && g.audience === "selected_member" && g.active,
            ).length
            const who = [whole && "Team", people > 0 && `${people} ${people === 1 ? "person" : "people"}`]
              .filter(Boolean)
              .join(", ")
            const row = (actions: React.ReactNode) => (
              <ListRow key={m.machine_id}>
                <td>
                  <button
                    type="button"
                    aria-label={`Manage access to ${m.alias}`}
                    onClick={() => setEditing(m.machine_id)}
                    className="block w-full truncate text-left font-medium outline-none after:absolute after:inset-0 focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
                  >
                    {m.alias}
                  </button>
                </td>
                <td className="truncate text-muted-foreground">{who || "No access"}</td>
                <td className="text-right">{actions}</td>
              </ListRow>
            )
            if (!admin || m.owner_team_id !== team.team_id) return row(null)
            return (
              <RowMenus
                key={m.machine_id}
                label={`Actions for ${m.alias}`}
                entries={[
                  { kind: "item", label: "Move to Personal", icon: UserIcon, onSelect: () => setMoving(m.machine_id) },
                ]}
                row={row}
              />
            )
          })}
        </tbody>
      </ListTable>
      {moving && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setMoving(null)}
          title={`Move ${machines.find((m) => m.machine_id === moving)?.alias ?? "this machine"} to Personal?`}
          description="It goes back to the member who added it. The team’s access to it ends."
          action="Move to Personal"
          pending="Moving…"
          mutation={{
            mutationFn: () => moveMachine(team, moving, "transfer_to_personal"),
            onSuccess: async () => {
              await queryClient.invalidateQueries({ queryKey: teamQuery(team.team_id).queryKey })
              await queryClient.invalidateQueries({ queryKey: ["machines"] })
            },
          }}
        />
      )}
      <Dialog open={Boolean(machine)} onOpenChange={(open) => !open && setEditing(null)}>
        <DialogContent className="gap-4 sm:max-w-md">
          {machine && (
            <AccessForm
              team={team}
              machineId={machine.machine_id}
              alias={machine.alias}
              names={names}
              onDone={() => setEditing(null)}
            />
          )}
        </DialogContent>
      </Dialog>
    </Section>
  )
}

export function AccessForm({
  team,
  machineId,
  alias,
  names,
  onDone,
}: {
  team: Team
  machineId: string
  alias: string
  names: Map<string, string>
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const [account, setAccount] = useState("")
  const audience: Audience = { account }
  const current = grantFor(team, machineId, audience)
  const [edits, setEdits] = useState<Record<string, string[]>>({})
  const have: string[] = current?.active ? current.capabilities : []
  const checked = edits[account] ?? have
  const people = team.members.filter((m) => m.active)

  const save = useMutation({
    mutationFn: () => {
      const chosen = machineCapabilities.map((c) => c.id as string).filter((id) => checked.includes(id))
      // The server needs at least one capability even for a grant it switches off, so removing all
      // access sends the set the grant had.
      const kept = chosen.length ? chosen : (current?.capabilities ?? [])
      return grantMachine(team, machineId, audience, kept, chosen.length > 0)
    },
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: teamQuery(team.team_id).queryKey })
      await queryClient.invalidateQueries({ queryKey: ["machines"] })
      onDone()
    },
  })
  const unchanged = checked.length === have.length && checked.every((id) => have.includes(id))
  const nothingToRemove = !checked.length && !current
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        save.mutate()
      }}
    >
      <DialogHeader>
        <DialogTitle>Access to {alias}</DialogTitle>
      </DialogHeader>
      <Field className="gap-1.5">
        <FieldLabel htmlFor="machine-access-audience">Who</FieldLabel>
        <NativeSelect id="machine-access-audience" value={account} onChange={(event) => setAccount(event.target.value)}>
          <option value="">Everyone in the team</option>
          {people.map((member) => (
            <option key={member.account_id} value={member.account_id}>
              {names.get(member.account_id)}
            </option>
          ))}
        </NativeSelect>
        {account && <p className="text-xs text-muted-foreground">Added to what the whole team has.</p>}
      </Field>
      <ul className="flex flex-col gap-3">
        {machineCapabilities.map((capability) => (
          <li key={capability.id}>
            <Label className="flex cursor-pointer items-start gap-2.5 text-sm">
              <Checkbox
                className="mt-0.5"
                checked={checked.includes(capability.id)}
                onCheckedChange={(on) =>
                  setEdits({
                    ...edits,
                    [account]: on ? [...checked, capability.id] : checked.filter((id) => id !== capability.id),
                  })
                }
              />
              <span className="flex flex-col">
                <span className="font-medium">{capability.label}</span>
                <span className="text-xs text-muted-foreground">{capability.hint}</span>
                {capability.id === "private_access" && !team.allow_private_access && (
                  <span className="text-xs text-muted-foreground">
                    The team has not allowed private access yet. An owner or admin turns it on in Settings.
                  </span>
                )}
              </span>
            </Label>
          </li>
        ))}
      </ul>
      {save.isError && (
        <p className="text-sm text-destructive">
          <ErrorMessage error={save.error} />
        </p>
      )}
      <DialogFooter>
        <Button type="submit" size="lg" disabled={save.isPending || unchanged || nothingToRemove}>
          {save.isPending ? "Saving…" : "Save access"}
        </Button>
      </DialogFooter>
    </form>
  )
}
