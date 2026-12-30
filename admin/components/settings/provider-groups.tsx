"use client"

import { PlusIcon, XIcon } from "@phosphor-icons/react"
import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Button } from "@/components/button"
import { Failed } from "@/components/error-reference"
import { Input } from "@/components/input"
import { teamName } from "@/components/links"
import type { DialogControl } from "@/components/row-menu"
import { SimpleSelect } from "@/components/select"
import { act, operatorAction, useApiQuery, type Data, type Schemas } from "@/lib/api"
import { useAllPages } from "@/lib/paging"

export type Provider = Data<"/v1/admin/settings/sign-in/providers">[number]
type GroupRole = Schemas["SignInGroupRole"]

export const providerPath = (id: string) => `/v1/admin/settings/sign-in/providers/${encodeURIComponent(id)}`
export const useProviders = () => useApiQuery<Provider[]>(["sign-in-providers"], "/v1/admin/settings/sign-in/providers")

const none = "none"
const roles = [
  { value: "member", label: "Member" },
  { value: "auditor", label: "Auditor" },
  { value: "admin", label: "Admin" },
]

/** The groups with their team and role, then those the last test brought that give nothing yet. */
const rowsOf = ({ groups, tested }: Provider): GroupRole[] => [
  ...groups,
  ...(tested?.names ?? [])
    .filter((name) => !groups.some((each) => each.group === name))
    .map((group) => ({ group, team_id: none, role: "member" as const })),
]

/** Which team and role each of the provider's groups gives, and a test sign-in that shows the groups it sends. */
export function ProviderGroups({ provider, ...control }: { provider: Provider } & DialogControl) {
  const teams = useAllPages<Schemas["OperatorTeam"]>("/v1/admin/teams?state=active")
  const [rows, setRows] = useState(() => rowsOf(provider))
  const set = (index: number, change: Partial<GroupRole>) =>
    setRows(rows.map((row, at) => (at === index ? { ...row, ...change } : row)))
  const test = useMutation({
    mutationFn: () => act<{ url: string }>("POST", `${providerPath(provider.provider_id)}/test`, provider.provider_id),
    onSuccess: ({ url }) => window.location.assign(url),
  })
  const groups = rows
    .map((row) => ({ ...row, group: row.group.trim() }))
    .filter((row) => row.group !== "" && row.team_id !== none)
  const twice = new Set(groups.map((row) => JSON.stringify([row.group, row.team_id]))).size < groups.length
  const { tested } = provider
  return (
    <ActionDialog
      {...control}
      wide
      title={`Groups of ${provider.name}`}
      description="People in a group join its team at their next sign-in, and leave it when they are no longer in the group."
      target={provider.provider_id}
      submitLabel="Save"
      pendingLabel="Saving…"
      valid={!twice}
      run={(h) => operatorAction("PUT", `${providerPath(provider.provider_id)}/groups`, h, { groups })}
    >
      <div className="flex items-center justify-between gap-4 text-sm">
        <span className="text-muted-foreground">
          {!tested
            ? "A test shows which groups the provider sends."
            : !tested.sent
              ? "The provider sent no groups in the last test."
              : `Groups in the last test: ${tested.names.join(", ") || "none"}`}
        </span>
        <Button type="button" variant="outline" disabled={test.isPending} onClick={() => test.mutate()}>
          Test
        </Button>
      </div>
      <Failed error={test.error} />
      {provider.groups_error && <p className="text-sm text-destructive">{provider.groups_error}</p>}
      {rows.map((row, index) => (
        <div key={index} className="grid grid-cols-[1fr_auto] items-center gap-2 sm:grid-cols-[1fr_11rem_8rem_auto]">
          <Input
            aria-label="Group"
            placeholder="Group"
            autoComplete="off"
            maxLength={256}
            value={row.group}
            onChange={(event) => set(index, { group: event.target.value })}
          />
          <SimpleSelect
            aria-label="Team"
            className="w-full max-sm:order-1"
            value={row.team_id}
            onValueChange={(team_id) => set(index, { team_id })}
            options={[
              { value: none, label: "No team" },
              ...(teams.data ?? []).map((team) => ({ value: team.id, label: teamName(team) })),
            ]}
          />
          <SimpleSelect
            aria-label="Role"
            className="w-full max-sm:order-1"
            value={row.role}
            onValueChange={(role) => set(index, { role: role as GroupRole["role"] })}
            options={roles}
          />
          <Button
            type="button"
            variant="ghost"
            size="icon"
            aria-label={`Remove ${row.group || "this group"}`}
            onClick={() => setRows(rows.filter((_, at) => at !== index))}
          >
            <XIcon />
          </Button>
        </div>
      ))}
      <div>
        <Button
          type="button"
          variant="outline"
          onClick={() => setRows([...rows, { group: "", team_id: none, role: "member" }])}
        >
          <PlusIcon data-icon="inline-start" />
          Add group
        </Button>
      </div>
      {twice && <p className="text-sm text-destructive">A group gives a team only one role.</p>}
    </ActionDialog>
  )
}
