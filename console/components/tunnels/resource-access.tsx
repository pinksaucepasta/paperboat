"use client"

import { PlusIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { useApiQuery } from "@/lib/api"
import { grantPermissions, memberEmails, setResourceGrant, teamQuery, type Team } from "@/lib/teams"
import { ConfirmAction } from "@/components/list-toolbar"
import { ErrorMessage } from "@/components/error-reference"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogFooter, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Skeleton } from "@/components/ui/skeleton"

type Kind = "preview" | "tunnel"
const select =
  "h-9 rounded-md border border-input bg-transparent px-2.5 text-sm outline-none focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/30"

/**
 * Who in the team may open or manage this preview or tunnel: one row per member with their permissions
 * together, granted and revoked here by the team's owners and admins (the team page lists members and roles only).
 */
export function ResourceAccess({ kind, id, team }: { kind: Kind; id: string; team: string }) {
  const queryClient = useQueryClient()
  const data = useApiQuery(teamQuery(team)).data
  const [adding, setAdding] = useState(false)
  const [revoking, setRevoking] = useState<string | null>(null)
  if (!data) return <Skeleton className="my-3 h-12 w-full" />
  const emails = memberEmails(data, undefined)
  const email = (account: string) => emails.get(account) ?? account
  const label = (permission: string) =>
    grantPermissions[kind].find((entry) => entry.id === permission)?.label ?? permission
  const rows = new Map<string, string[]>()
  for (const grant of data.grants)
    if (grant.active && grant.resource_kind === kind && grant.resource_id === id)
      rows.set(grant.account_id, [...(rows.get(grant.account_id) ?? []), grant.permission])
  const refresh = () => queryClient.invalidateQueries({ queryKey: teamQuery(team).queryKey })
  return (
    <div className="flex flex-col">
      {[...rows].map(([account, permissions]) => (
        <div key={account} className="flex min-h-12 items-center justify-between gap-4 border-b border-divider text-sm">
          <div className="flex min-w-0 flex-col sm:flex-row sm:items-baseline sm:gap-4">
            <span className="truncate">{email(account)}</span>
            <span className="truncate text-muted-foreground">{permissions.map(label).join(", ")}</span>
          </div>
          <Button variant="outline" size="sm" onClick={() => setRevoking(account)}>
            Revoke
          </Button>
        </div>
      ))}
      <div className="flex items-center justify-between gap-4 py-3 text-sm text-muted-foreground">
        {rows.size === 0 ? "No member has access yet." : <span />}
        <Button variant="outline" onClick={() => setAdding(true)}>
          <PlusIcon data-icon="inline-start" />
          Give access
        </Button>
      </div>
      {adding && (
        <GiveAccess kind={kind} id={id} team={data} emails={emails} onClose={() => setAdding(false)} onDone={refresh} />
      )}
      {revoking && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setRevoking(null)}
          title={`Revoke ${email(revoking)}'s access?`}
          description={`${email(revoking)} loses ${(rows.get(revoking) ?? []).map(label).join(", ").toLowerCase()} on this ${kind}.`}
          action="Revoke"
          pending="Revoking…"
          mutation={{
            mutationFn: async () => {
              for (const permission of rows.get(revoking) ?? [])
                await setResourceGrant(data, { account: revoking, kind, resource: id, permission }, false)
            },
            onSuccess: refresh,
          }}
        />
      )}
    </div>
  )
}

function GiveAccess({
  kind,
  id,
  team,
  emails,
  onClose,
  onDone,
}: {
  kind: Kind
  id: string
  team: Team
  emails: Map<string, string>
  onClose: () => void
  onDone: () => void
}) {
  const [account, setAccount] = useState("")
  const [chosen, setChosen] = useState<string[]>([grantPermissions[kind][0].id])
  const save = useMutation({
    mutationFn: async () => {
      for (const permission of chosen) await setResourceGrant(team, { account, kind, resource: id, permission }, true)
    },
    onSuccess: () => {
      onDone()
      onClose()
    },
  })
  return (
    <Dialog open onOpenChange={(open) => !open && !save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>Give access</DialogTitle>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (account && chosen.length) save.mutate()
          }}
        >
          <Field className="gap-1.5">
            <FieldLabel htmlFor="resource-access-member">Member</FieldLabel>
            <select
              id="resource-access-member"
              className={select}
              value={account}
              onChange={(event) => setAccount(event.target.value)}
            >
              <option value="">Choose a member</option>
              {team.members
                .filter((member) => member.active)
                .map((member) => (
                  <option key={member.account_id} value={member.account_id}>
                    {emails.get(member.account_id) ?? member.display_name ?? member.account_id}
                  </option>
                ))}
            </select>
          </Field>
          <ul className="flex flex-col gap-2.5">
            {grantPermissions[kind].map((entry) => (
              <li key={entry.id}>
                <label className="flex cursor-pointer items-center gap-2.5 text-sm">
                  <Checkbox
                    checked={chosen.includes(entry.id)}
                    onCheckedChange={(on) =>
                      setChosen(on ? [...chosen, entry.id] : chosen.filter((value) => value !== entry.id))
                    }
                  />
                  {entry.label}
                </label>
              </li>
            ))}
          </ul>
          {save.isError && (
            <p className="text-sm text-destructive">
              <ErrorMessage error={save.error} />
            </p>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" size="lg" onClick={onClose} disabled={save.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!account || !chosen.length || save.isPending}>
              {save.isPending ? "Saving…" : "Give access"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
