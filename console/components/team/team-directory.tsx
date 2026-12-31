"use client"

import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import {
  readGoogle,
  removeScimToken,
  stopScim,
  updateDirectory,
  type DirectoryGroup,
  type TeamIdentity,
} from "@/lib/identity"
import { roleLabels, type Team } from "@/lib/teams"
import { useTimeFormat } from "@/lib/use-time-format"
import { Button } from "@/components/button"
import { CommandGroup, CommandItem } from "@/components/command"
import { copyShown, CopyText } from "@/components/copy-button"
import { pickerOption } from "@/components/crumb-picker"
import { Failed } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { ConfirmAction } from "@/components/list-toolbar"
import { SearchPicker } from "@/components/search-picker"
import { Row, Section, SettingRow } from "@/components/section"
import { SimpleSelect } from "@/components/select"
import { Switch } from "@/components/switch"
import { DirectoryLog } from "@/components/team/directory-log"
import { DirectorySetup } from "@/components/team/directory-setup"
import { useSaveIdentity } from "@/components/team/team-security"

type Props = { team: Team; identity: TeamIdentity }

/** People and groups from the company: sent or read all the time, or the groups named at each sign-in. */
export function TeamDirectory({ team, identity }: Props) {
  const [setup, setSetup] = useState(false)
  const { directory, sso, can_manage: canManage } = identity
  const google = directory.source === "google"
  const ownerOnly =
    directory.enabled && !identity.can_map_admins && directory.groups.some((group) => group.role === "admin")
  return (
    <>
      <Section
        title="Directory sync"
        info={{
          title: "Directory sync",
          body: "Your company’s provider adds and removes members, and its groups decide their roles.",
        }}
        action={
          canManage && (
            <Button
              variant="outline"
              disabled={directory.tokens.length > 1 || ownerOnly}
              title={ownerOnly ? "Only the owner, while a group gives the Admin role" : undefined}
              onClick={() => setSetup(true)}
            >
              {google ? "New key" : directory.enabled ? "New token" : "Set up"}
            </Button>
          )
        }
      >
        {!directory.enabled && (
          <p className="border-b border-divider py-3 text-sm text-muted-foreground">
            {sso.oidc?.kind === "google" ? "Off. Google sends no groups at sign-in." : "Off."}
          </p>
        )}
        {directory.error && <p className="border-b border-divider py-3 text-sm text-destructive">{directory.error}</p>}
        {google ? (
          <Google team={team} identity={identity} />
        ) : (
          directory.enabled && <Scim team={team} identity={identity} />
        )}
        {directory.source !== "" && <Groups team={team} identity={identity} renew={() => setSetup(true)} />}
        {directory.enabled && canManage && <TurnOff team={team} />}
      </Section>
      {(directory.enabled || sso.kind === "oidc") && <DirectoryLog team={team.team_id} />}
      {setup && <DirectorySetup team={team.team_id} google={google} close={() => setSetup(false)} />}
    </>
  )
}

const lastSync = "Last sync"

function Google({ team, identity }: Props) {
  const save = useSaveIdentity(team.team_id)
  const time = useTimeFormat()
  const [confirming, setConfirming] = useState(false)
  const { directory, can_manage: canManage } = identity
  const read = useMutation({ mutationFn: () => readGoogle(team.team_id, false), onSuccess: save })
  if (!directory.google) return null
  const { client_email, read_at, held } = directory.google
  const people = `${held} people`
  return (
    <>
      <Row label="Service account">
        <span title={client_email}>{client_email}</span>
      </Row>
      <Row label="People at Google">{directory.users}</Row>
      <SettingRow label={lastSync} description={read_at ? time.dateTime(read_at) : "Not yet"}>
        {canManage && (
          <Button variant="outline" disabled={read.isPending} onClick={() => read.mutate()}>
            Sync now
          </Button>
        )}
      </SettingRow>
      <Failed error={read.error} />
      {held > 0 && (
        <SettingRow
          label={`Google’s answer would remove ${people}`}
          description="That is more than half, so nobody is removed until you confirm it."
        >
          {canManage && (
            <Button variant="destructive" onClick={() => setConfirming(true)}>
              Remove {people}
            </Button>
          )}
        </SettingRow>
      )}
      <ConfirmAction
        open={confirming}
        onOpenChange={setConfirming}
        title={`Remove ${people}?`}
        description="They lose the team at the next sync. Their private accounts stay."
        action="Remove"
        pending="Removing…"
        mutation={{ mutationFn: () => readGoogle(team.team_id, true), onSuccess: save }}
      />
    </>
  )
}

function Scim({ team, identity }: Props) {
  const save = useSaveIdentity(team.team_id)
  const time = useTimeFormat()
  const [removing, setRemoving] = useState<string>()
  const { directory, can_manage: canManage } = identity
  return (
    <>
      <Row label="SCIM address">
        <CopyText value={directory.base_url} className={copyShown} />
      </Row>
      {directory.tokens.map((token) => (
        <SettingRow
          key={token.id}
          label={`Token of ${time.date(token.created_at, "date")}`}
          description={token.last_used_at ? `Last used ${time.dateTime(token.last_used_at)}` : "Never used"}
        >
          {canManage && (
            <Button variant="outline" onClick={() => setRemoving(token.id)}>
              Remove
            </Button>
          )}
        </SettingRow>
      ))}
      <Row label="People">{directory.users}</Row>
      <Row label={lastSync}>{directory.synced_at ? time.dateTime(directory.synced_at) : "Not yet"}</Row>
      <ConfirmAction
        open={Boolean(removing)}
        onOpenChange={() => setRemoving(undefined)}
        title="Remove this token?"
        description="Your provider can no longer use it."
        action="Remove"
        pending="Removing…"
        mutation={{ mutationFn: () => removeScimToken(team.team_id, removing ?? ""), onSuccess: save }}
      />
    </>
  )
}

function TurnOff({ team }: { team: Team }) {
  const save = useSaveIdentity(team.team_id)
  const [stopping, setStopping] = useState(false)
  return (
    <SettingRow label="Turn off directory sync" description="Everyone stays and becomes an ordinary member.">
      <Button variant="outline" onClick={() => setStopping(true)}>
        Turn off
      </Button>
      <ConfirmAction
        open={stopping}
        onOpenChange={setStopping}
        title="Turn off directory sync?"
        description="Your provider no longer adds or removes anybody, and the roles of its groups are forgotten."
        action="Turn off"
        pending="Turning off…"
        mutation={{ mutationFn: () => stopScim(team.team_id), onSuccess: save }}
      />
    </SettingRow>
  )
}

const none = "none"
const roles = [
  { value: none, label: "No role" },
  ...["admin", "billing", "auditor", "member"].map((role) => ({ value: role, label: roleLabels[role] })),
]

/** Which group gives which role. The groups of a sign-in can be entered before anybody in them has come. */
function Groups({ team, identity, renew }: Props & { renew: () => void }) {
  const save = useSaveIdentity(team.team_id)
  const [name, setName] = useState("")
  const [admins, setAdmins] = useState<DirectoryGroup>()
  const { directory, can_manage: canManage } = identity
  const change = useMutation({
    mutationFn: ({
      groups = {},
      mappedOnly = directory.mapped_only,
    }: {
      groups?: Record<string, string>
      mappedOnly?: boolean
    }) => updateDirectory(team.team_id, groups, mappedOnly),
    onSuccess: save,
  })
  const off = !canManage || change.isPending
  const options = roles.map((role) =>
    role.value === "admin" && !identity.can_map_admins
      ? { ...role, label: canManage ? "Admin (only the owner)" : role.label, disabled: true }
      : role,
  )
  const scim = directory.enabled
  const google = directory.source === "google"
  // A company has hundreds of groups; the ones that give a role are listed, the others are picked.
  const mapped = directory.groups.filter((group) => group.role)
  const others = directory.groups.filter((group) => !group.role)
  return (
    <>
      {scim && (
        <SettingRow
          label="Only people in mapped groups"
          description="Only members of a group below that gives a role join the team."
        >
          <Switch
            aria-label="Only people in mapped groups"
            checked={directory.mapped_only}
            disabled={off}
            onCheckedChange={(mappedOnly) => change.mutate({ mappedOnly })}
          />
        </SettingRow>
      )}
      {!scim && directory.tested?.sent === false && (
        <p className="border-b border-divider py-3 text-sm text-muted-foreground">
          Your provider sent no groups in the last test sign-in.
        </p>
      )}
      {mapped.map((group) => (
        <Row key={group.id} label={<span className="wrap-anywhere">{group.name}</span>} htmlFor={`group-${group.id}`}>
          <SimpleSelect
            id={`group-${group.id}`}
            className="w-28 sm:w-40"
            value={group.role || none}
            disabled={off || (group.role === "admin" && !identity.can_map_admins)}
            onValueChange={(next) =>
              next === "admin" && directory.others_made.length
                ? setAdmins(group)
                : change.mutate({ groups: { [group.id]: next === none ? "" : next } })
            }
            options={options}
          />
        </Row>
      ))}
      {scim && !directory.groups.length && (
        <p className="border-b border-divider py-3 text-sm text-muted-foreground">
          Your provider has sent no groups yet.
        </p>
      )}
      {canManage && others.length > 0 && (
        <Row label="Add a group">
          <div className="w-60 max-w-full">
            <GroupPicker
              groups={others}
              disabled={off}
              onPick={(id) => change.mutate({ groups: { [id]: "member" } })}
            />
          </div>
        </Row>
      )}
      {!scim && canManage && (
        <form
          className="flex items-end gap-2 py-3 sm:max-w-md"
          onSubmit={(event) => {
            event.preventDefault()
            const group = name.trim()
            if (group) change.mutate({ groups: { [group]: "member" } }, { onSuccess: () => setName("") })
          }}
        >
          <TextField label="Group at sign-in" autoComplete="off" maxLength={256} value={name} onChange={setName} />
          <Button variant="outline" type="submit" disabled={off || !name.trim()}>
            Add group
          </Button>
        </form>
      )}
      <Failed error={change.error} />
      <ConfirmAction
        open={Boolean(admins)}
        onOpenChange={() => setAdmins(undefined)}
        title="Make this group admins?"
        description={
          <>
            Everyone in <span className="wrap-anywhere">{admins?.name}</span> becomes an admin.{" "}
            {directory.others_made.join(" and ")} made the {google ? "key" : "token"} in use and may still have it.{" "}
            <Button
              variant="link"
              className="h-auto p-0"
              onClick={() => {
                setAdmins(undefined)
                renew()
              }}
            >
              {google ? "Replace the key" : "Create a new token"}
            </Button>
          </>
        }
        action="Make admins"
        pending="Saving…"
        destructive={false}
        mutation={{
          mutationFn: () => updateDirectory(team.team_id, { [admins?.id ?? ""]: "admin" }, directory.mapped_only),
          onSuccess: save,
        }}
      />
    </>
  )
}

function GroupPicker({
  groups,
  disabled,
  onPick,
}: {
  groups: DirectoryGroup[]
  disabled: boolean
  onPick: (id: string) => void
}) {
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState("")
  return (
    <SearchPicker
      open={open}
      onOpenChange={setOpen}
      search={search}
      onSearch={setSearch}
      field
      placeholder="Search groups"
      empty="No groups found"
      trigger={<span className="truncate text-muted-foreground">Choose a group</span>}
    >
      <CommandGroup>
        {groups.map((group) => (
          <CommandItem
            key={group.id}
            value={group.id}
            keywords={[group.name]}
            disabled={disabled}
            className={pickerOption}
            onSelect={() => {
              onPick(group.id)
              setOpen(false)
              setSearch("")
            }}
          >
            <span className="truncate">{group.name}</span>
          </CommandItem>
        ))}
      </CommandGroup>
    </SearchPicker>
  )
}
