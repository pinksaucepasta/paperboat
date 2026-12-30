"use client"

import { UserIcon } from "@phosphor-icons/react"
import { keepPreviousData, useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { useApiQuery } from "@/lib/api"
import type { components } from "@/lib/api-schema"
import {
  accessBox,
  accessChange,
  blockedPorts,
  changeMachineAccess,
  machineAccessOfQuery,
  machineAccessQuery,
  machineCapabilities,
  maximumAccessPeople,
  moveMachine,
  teamQuery,
  whichPeople,
  type MachineCapability,
  type Team,
} from "@/lib/teams"
import { cn } from "@/lib/utils"
import { LoadError } from "@/components/load-error"
import { MemberPicker } from "@/components/member-picker"
import { ConfirmAction } from "@/components/list-toolbar"
import { RowMenus } from "@/components/row-menus"
import { Section } from "@/components/section"
import { Button } from "@/components/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldTitle } from "@/components/ui/field"
import { Skeleton } from "@/components/ui/skeleton"
import { ErrorMessage } from "@/components/error-reference"
import { Label } from "@/components/label"
import { Table } from "@/components/data-table"

/** A dash instead of the check: some of the chosen people have it, some do not. */
const mixedBox =
  "data-indeterminate:border-primary data-indeterminate:bg-primary data-indeterminate:text-primary-foreground dark:data-indeterminate:bg-primary data-indeterminate:before:h-0.5 data-indeterminate:before:w-2 data-indeterminate:before:rounded-full data-indeterminate:before:bg-current data-indeterminate:[&_svg]:hidden"

type Row = components["schemas"]["TeamMachineAccessRow"]

function whoHasAccess({ team, people }: Row) {
  const who = [team.length > 0 && "Team", people > 0 && `${people} ${people === 1 ? "person" : "people"}`]
  return who.filter(Boolean).join(", ") || "No access"
}

/**
 * What members may do on the team's machines. Owners and admins (and a machine's owner) choose, per
 * machine, the actions the whole team or some members may use; the policy file's other rules show beside that.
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
  const access = useApiQuery({ ...machineAccessQuery(team.team_id), enabled: machines.length > 0 })
  const rows = new Map(access.data?.map((row) => [row.machine_id, row]))
  // An owner or admin always has the section to link to, machines or not; a member who manages none sees nothing.
  if (!machines.length && !admin) return null
  const machine = machines.find((m) => m.machine_id === editing)
  return (
    <Section
      title="Machine access"
      info={{
        title: "Who can use a machine",
        body: "Members can use a machine once you give them access here or a rule in the policy file allows it.",
      }}
    >
      <Table
        data-machine-access
        lastLine
        empty="No machines yet"
        items={machines}
        rowKey={(m) => m.machine_id}
        menu={(m, draw) =>
          admin && m.owner_team_id === team.team_id ? (
            <RowMenus
              label={`Actions for ${m.alias}`}
              entries={[
                { kind: "item", label: "Move to Personal", icon: UserIcon, onSelect: () => setMoving(m.machine_id) },
              ]}
              row={draw}
            />
          ) : (
            draw()
          )
        }
        columns={[
          {
            header: "Machine",
            className: "w-1/2",
            cell: (m) => (
              <button
                type="button"
                aria-label={`Manage access to ${m.alias}`}
                onClick={() => setEditing(m.machine_id)}
                className="block w-full truncate text-left font-medium outline-none after:absolute after:inset-0 focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
              >
                {m.alias}
              </button>
            ),
          },
          {
            header: "Who has access",
            cell: (m) => {
              const row = rows.get(m.machine_id)
              if (row) return whoHasAccess(row)
              return access.isError ? "Unknown" : <Skeleton className="h-4 w-20" />
            },
          },
        ]}
      />
      {access.isError && <LoadError what="who has access" error={access.error} retry={() => access.refetch()} />}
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

function AccessForm({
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
  const [everyone, setEveryone] = useState(true)
  const [people, setPeople] = useState<string[]>([])
  const [touched, setTouched] = useState<Partial<Record<MachineCapability, boolean>>>({})
  const accounts = everyone ? [] : people
  const access = useApiQuery({
    ...machineAccessOfQuery(team.team_id, machineId, accounts),
    placeholderData: keepPreviousData,
  })
  const nobody = !everyone && people.length === 0
  const atLimit = !everyone && people.length >= maximumAccessPeople
  const entries = nobody ? [] : (access.data?.items.filter((entry) => Boolean(entry.account_id) !== everyone) ?? [])
  const change = accessChange(entries, touched)
  const waiting = access.isError || access.isPlaceholderData || !access.data || nobody

  const save = useMutation({
    mutationFn: () => changeMachineAccess(team, machineId, accounts, change),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: teamQuery(team.team_id).queryKey })
      await queryClient.invalidateQueries({ queryKey: ["machines"] })
      onDone()
    },
  })
  const nameOf = (account: string) => names.get(account) ?? account
  /** " for Ben Osei": who a line is about when it is not everybody chosen. */
  const about = (word: "to" | "for", some: typeof entries) => {
    const which = whichPeople(
      some.map((entry) => nameOf(entry.account_id)),
      entries.length,
    )
    return which && ` ${word} ${which}`
  }
  const who = everyone
    ? "Everyone in the team"
    : people.length > 2
      ? `${nameOf(people[0])} and ${people.length - 1} more`
      : people.map(nameOf).join(", ")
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
        <FieldTitle>Who</FieldTitle>
        <MemberPicker
          team={team.team_id}
          value={who}
          placeholder="Choose members"
          name={(member) => names.get(member.account_id) ?? member.email ?? member.account_id}
          several
          chosen={({ account_id }) => !everyone && people.includes(account_id)}
          disabled={({ account_id }) => atLimit && !people.includes(account_id)}
          onPick={({ account_id }) => {
            const now = everyone ? [] : people
            if (!now.includes(account_id) && now.length >= maximumAccessPeople) return
            setEveryone(false)
            setTouched({})
            setPeople(now.includes(account_id) ? now.filter((id) => id !== account_id) : [...now, account_id])
          }}
          everyone={{
            chosen: everyone,
            onPick: () => {
              setEveryone(true)
              setTouched({})
            },
          }}
        />
        {!everyone && (
          <p className="text-xs text-muted-foreground">
            Added to what the whole team has.{atLimit ? ` At most ${maximumAccessPeople} people at once.` : ""}
          </p>
        )}
      </Field>
      {access.isError ? (
        <LoadError what="who has access" error={access.error} retry={() => access.refetch()} />
      ) : !access.data || access.isPlaceholderData ? (
        <Skeleton className="h-72 w-full" />
      ) : (
        <ul className="flex flex-col gap-3">
          {machineCapabilities.map((capability) => {
            const box = accessBox(entries, capability.id, touched[capability.id])
            // Until the team allows private access nothing is reachable, so who may reach what is not said.
            const off = capability.id === "private_access" && !team.allow_private_access
            return (
              <li key={capability.id}>
                <Label className="flex cursor-pointer items-start gap-2.5 text-sm">
                  <Checkbox
                    className={cn("mt-0.5", mixedBox)}
                    checked={box.checked}
                    indeterminate={box.mixed}
                    disabled={box.fixed || waiting}
                    onCheckedChange={(on) => setTouched({ ...touched, [capability.id]: on })}
                  />
                  <span className="flex flex-col">
                    <span className="font-medium">{capability.label}</span>
                    <span className="text-xs text-muted-foreground">{capability.hint}</span>
                    {!off && box.byPolicy.length > 0 && (
                      <span className="text-xs text-muted-foreground">
                        Given{about("to", box.byPolicy)} by the{" "}
                        <Link href="/access" className="underline underline-offset-4">
                          access policy
                        </Link>
                      </span>
                    )}
                    {!off && box.blocked.length > 0 && (
                      <span className="text-xs text-muted-foreground">
                        Blocked{about("for", box.blocked)} by the{" "}
                        <Link href="/access" className="underline underline-offset-4">
                          access policy
                        </Link>
                      </span>
                    )}
                    {!off &&
                      capability.id === "private_access" &&
                      (
                        [
                          ["blocked_ports", "machine’s owner"],
                          ["team_blocked_ports", "team’s policy"],
                        ] as const
                      ).map(([field, by]) =>
                        blockedPorts(entries, (entry) => entry[field]).map(({ text, people }) => (
                          <span key={field + text} className="text-xs text-muted-foreground">
                            {text} blocked{about("for", people)} by the {by}
                          </span>
                        )),
                      )}
                    {off && (
                      <span className="text-xs text-muted-foreground">
                        The team has not allowed private access yet. An owner or admin turns it on in Settings.
                      </span>
                    )}
                  </span>
                </Label>
              </li>
            )
          })}
        </ul>
      )}
      {save.isError && (
        <p className="text-sm text-destructive">
          <ErrorMessage error={save.error} />
        </p>
      )}
      <DialogFooter>
        <Button type="button" size="lg" variant="outline" disabled={save.isPending} onClick={onDone}>
          Cancel
        </Button>
        <Button
          type="submit"
          size="lg"
          disabled={save.isPending || waiting || !(change.add.length || change.remove.length)}
        >
          {save.isPending ? "Saving…" : "Save access"}
        </Button>
      </DialogFooter>
    </form>
  )
}
