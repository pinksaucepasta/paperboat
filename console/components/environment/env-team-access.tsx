"use client"

import { useCount } from "@/lib/last-count"
import { KeyIcon, PencilSimpleIcon, EyeIcon, UserMinusIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { meQuery, useApiQuery, type Workspace } from "@/lib/api"
import {
  createTeamVault,
  grantTeamKey,
  readTeamVault,
  rotateTeamVault,
  type TeamMember,
  type VaultTeam,
} from "@/lib/envvault/manage"
import { count } from "@/lib/format"
import { setResourceGrant, teamQuery } from "@/lib/teams"
import { useUnlocked } from "@/components/environment/env-gate"
import { useTeamVariables } from "@/components/environment/env-place"
import { ErrorMessage } from "@/components/error-reference"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Section, SectionHeading, SettingRow } from "@/components/section"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { Table } from "@/components/data-table"

type Confirm = "on" | "rotate" | "reset"

/** What a member can do, and whether they hold the team's current key: without it they can't open the variables. */
const accessOf = (member: TeamMember) =>
  member.env_permission === "write" ? "Read and change" : member.env_permission === "read" ? "Read" : "None"
const needsKey = (member: TeamMember, state: VaultTeam) =>
  member.active && member.env_permission !== "" && member.grant_epoch !== state.key_epoch

/**
 * Environment settings in a team workspace: who can use the team's variables. They are encrypted with the team's own
 * key, which someone holding it gives each member from their unlocked browser.
 */
export function EnvTeamAccess() {
  const variables = useTeamVariables()
  const unlocked = useUnlocked()
  const client = useQueryClient()
  const [confirm, setConfirm] = useState<Confirm>()
  const refresh = () => client.invalidateQueries({ queryKey: ["env-team"] })
  // Whether the team had turned them on the last time.
  const on = useCount("team-variables", variables?.query.isSuccess ? Number(variables.on) : undefined, 1) === 1
  if (!variables) return null
  const { team, query } = variables
  const state = query.data
  const owner = team.role === "owner"
  const admin = owner || team.role === "admin"
  const close = (open: boolean) => !open && setConfirm(undefined)
  // A new key also changes what is listed, so the variables reload too.
  const changed = async () => {
    await refresh()
    await client.invalidateQueries({ queryKey: ["env-names"] })
  }
  const lockedNote = !unlocked && " Unlock your variables first."
  return (
    <>
      {query.isError && !state ? (
        <section className="flex flex-col gap-3">
          <SectionHeading title={`${team.name} variables`} />
          <LoadError what="who has access" error={query.error} retry={() => query.refetch()} />
        </section>
      ) : !on ? (
        <Section title={`${team.name} variables`}>
          <SettingRow
            label="Share variables with the team"
            description={
              owner ? (
                <>
                  Off. Members you give access to can use them on machines in {team.name}.{lockedNote}
                </>
              ) : (
                "Off. Only the team’s owner can turn them on."
              )
            }
          >
            {owner && (
              <Button variant="outline" disabled={!unlocked || !query.isSuccess} onClick={() => setConfirm("on")}>
                Turn on
              </Button>
            )}
          </SettingRow>
        </Section>
      ) : (
        <>
          <Members team={team} state={state ?? undefined} admin={admin} unlocked={unlocked} onChanged={refresh} />
          {admin && (
            <Section title={`${team.name} key`}>
              <SettingRow
                label="Replace the key"
                description={<>Do this after removing someone. Everyone else keeps access.{lockedNote}</>}
              >
                <Button variant="outline" disabled={!unlocked || !query.isSuccess} onClick={() => setConfirm("rotate")}>
                  Replace
                </Button>
              </SettingRow>
              {owner && (
                <SettingRow
                  label="Start over"
                  description={
                    <>Deletes every variable of the team, for when nobody has the key any more.{lockedNote}</>
                  }
                >
                  <DangerButton disabled={!unlocked || !query.isSuccess} onClick={() => setConfirm("reset")}>
                    Start over
                  </DangerButton>
                </SettingRow>
              )}
            </Section>
          )}
        </>
      )}
      <ConfirmAction
        open={confirm === "on"}
        onOpenChange={close}
        title={`Share variables with ${team.name}?`}
        description="They are encrypted with a key only members you choose get."
        action="Turn on"
        pending="Turning on…"
        mutation={{ mutationFn: () => createTeamVault(team.id), onSuccess: changed }}
      />
      <ConfirmAction
        open={confirm === "rotate"}
        onOpenChange={close}
        title={`Replace ${team.name}’s key?`}
        description="The team’s variables are encrypted again with a new key. Everyone with access gets it."
        action="Replace key"
        pending="Replacing…"
        confirmName={team.name}
        mutation={{ mutationFn: () => rotateTeamVault(team.id), onSuccess: changed }}
      />
      <ConfirmAction
        open={confirm === "reset"}
        onOpenChange={close}
        title={`Delete ${team.name}’s variables?`}
        description="Every team variable is deleted, then the team starts again with a new key. This can’t be undone."
        action="Delete and start over"
        pending="Deleting…"
        confirmName={team.name}
        mutation={{ mutationFn: () => rotateTeamVault(team.id, { lostKey: true }), onSuccess: changed }}
      />
    </>
  )
}

function Members({
  team,
  state,
  admin,
  unlocked,
  onChanged,
}: {
  team: Workspace
  /** Undefined while it loads. */
  state?: VaultTeam
  admin: boolean
  unlocked: boolean
  onChanged: () => Promise<unknown>
}) {
  const people = useApiQuery(teamQuery(team.id)).data?.members
  const me = useApiQuery(meQuery).data
  const name = (account: string) => {
    const person = people?.find((entry) => entry.account_id === account)
    return person?.display_name || (account === me?.id ? "You" : person?.email) || account
  }
  const members = state?.members.filter((member) => member.active)
  const waiting = state && members?.filter((member) => needsKey(member, state))
  const keyless = useCount("keyless", waiting?.length)
  const giveAll = useMutation({
    // One at a time: each is sealed to that member, and a failure names where it stopped.
    mutationFn: async (accounts: string[]) => {
      for (const account of accounts) await grantTeamKey(team.id, account)
    },
    onSettled: onChanged,
    onSuccess: (_, accounts) => toast.success(`${count(accounts.length, "member has", "members have")} the key`),
  })
  return (
    <section className="flex flex-col gap-3" data-team-access>
      <SectionHeading
        title={`Who can use ${team.name} variables`}
        action={
          admin && keyless > 0 ? (
            <Button
              size="lg"
              disabled={!waiting || !unlocked || giveAll.isPending}
              onClick={() => waiting && giveAll.mutate(waiting.map((member) => member.account_id))}
            >
              {giveAll.isPending ? "Giving the key…" : `Give ${count(keyless, "member", "members")} the key`}
            </Button>
          ) : undefined
        }
      />
      {giveAll.isError && (
        <p className="text-sm text-destructive">
          <ErrorMessage error={giveAll.error} />
        </p>
      )}
      <Table
        lastLine
        items={state && people && members}
        rowKey={(member) => member.account_id}
        rowProps={(member) => ({ "data-member": member.account_id })}
        menu={
          admin &&
          ((member, draw) =>
            state ? (
              <MemberMenu
                team={team}
                state={state}
                member={member}
                name={name(member.account_id)}
                unlocked={unlocked}
                onChanged={onChanged}
                row={draw}
              />
            ) : (
              draw()
            ))
        }
        placeholders={2}
        columns={[
          { header: "Member", bar: "w-36", cell: (member) => name(member.account_id) },
          {
            header: "Access",
            className: "w-[38%] sm:w-[30%]",
            cellClassName: "text-foreground",
            bar: "w-24",
            cell: (member) => (
              <div className="flex min-w-0 flex-col">
                <span className="truncate">{accessOf(member)}</span>
                {state && needsKey(member, state) && (
                  <span className="truncate text-xs text-muted-foreground">Needs the key</span>
                )}
              </div>
            ),
          },
        ]}
      />
    </section>
  )
}

function MemberMenu({
  team,
  state,
  member,
  name,
  unlocked,
  onChanged,
  row,
}: {
  team: Workspace
  state: VaultTeam
  member: TeamMember
  name: string
  unlocked: boolean
  onChanged: () => Promise<unknown>
  row: (actions?: React.ReactNode) => React.ReactElement
}) {
  const [removing, setRemoving] = useState(false)
  const permission = member.env_permission
  const waits = needsKey(member, state)
  const grant = (to: string, active: boolean) =>
    setResourceGrant(
      { team_id: team.id },
      { account: member.account_id, kind: "env", resource: team.id, permission: to },
      active,
    )
  const remove = async () => {
    await grant(permission, false)
    const left = (await readTeamVault(team.id))?.members.find((entry) => entry.account_id === member.account_id)
    // It takes away the member's own rule; one that covers everyone (or a group) still counts.
    if (left?.active && left.env_permission)
      throw new Error(`An access rule for more than ${name} still lets them in. Change it on the Access page.`)
  }
  const change = useMutation({
    mutationFn: async (action: "key" | "read" | "write") => {
      if (action === "key") return grantTeamKey(team.id, member.account_id)
      // One permission replaces the other on the server; taking either away would take both, and the key.
      return grant(action, true)
    },
    onSettled: onChanged,
    onError: (error) => toast.error(`Couldn’t change ${name}’s access`, { description: error.message }),
  })
  // Owners and admins always have access; an admin can't change another admin's.
  const mayChange = member.role === "member" || (team.role === "owner" && member.role !== "owner")
  const entries: Entry[] = [
    waits && {
      kind: "item" as const,
      label: "Give the key",
      icon: KeyIcon,
      disabled: !unlocked || change.isPending,
      onSelect: () => change.mutate("key"),
    },
    mayChange &&
      permission !== "read" && {
        kind: "item" as const,
        label: permission ? "Let them only read" : "Let them read",
        icon: EyeIcon,
        disabled: change.isPending,
        onSelect: () => change.mutate("read"),
      },
    mayChange &&
      permission !== "write" && {
        kind: "item" as const,
        label: "Let them read and change",
        icon: PencilSimpleIcon,
        disabled: change.isPending,
        onSelect: () => change.mutate("write"),
      },
    mayChange &&
      permission !== "" && {
        kind: "item" as const,
        label: "Remove access",
        icon: UserMinusIcon,
        destructive: true,
        onSelect: () => setRemoving(true),
      },
  ].filter((entry) => entry !== false)
  if (entries.length === 0) return row()
  return (
    <RowMenus
      label={`Actions for ${name}`}
      entries={entries}
      row={row}
      dialogs={
        <ConfirmAction
          open={removing}
          onOpenChange={setRemoving}
          title={`Remove ${name}’s access?`}
          description="They can’t open the team’s variables any more. Replace the key too if they may have kept a copy of it."
          action="Remove access"
          pending="Removing…"
          mutation={{ mutationFn: remove, onSettled: onChanged }}
        />
      }
    />
  )
}
