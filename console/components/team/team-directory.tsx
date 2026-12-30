"use client"

import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import { createScimToken, removeScimToken, stopScim, updateDirectory, type TeamIdentity } from "@/lib/identity"
import { roleLabels, type Team } from "@/lib/teams"
import { useTimeFormat } from "@/lib/use-time-format"
import { Button } from "@/components/button"
import { copyShown, CopyText } from "@/components/copy-button"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/dialog"
import { Failed } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { ConfirmAction } from "@/components/list-toolbar"
import { OneTimeSecret } from "@/components/one-time-secret"
import { Row, Section, SettingRow } from "@/components/section"
import { SimpleSelect } from "@/components/select"
import { Switch } from "@/components/switch"
import { useSaveIdentity } from "@/components/team/team-security"

type Props = { team: Team; identity: TeamIdentity }
type NewToken = Awaited<ReturnType<typeof createScimToken>>

/** People and groups from the company: sent by its provider all the time (SCIM), or the groups named at each sign-in. */
export function TeamDirectory({ team, identity }: Props) {
  const save = useSaveIdentity(team.team_id)
  const [made, setMade] = useState<NewToken>()
  const { directory, sso, can_manage: canManage } = identity
  const create = useMutation({
    mutationFn: () => createScimToken(team.team_id),
    onSuccess: (next) => {
      save(next.status)
      setMade(next)
    },
  })
  const full = directory.tokens.length > 1
  return (
    <Section
      title="Directory sync"
      info={{
        title: "Directory sync",
        body: "Your company’s provider adds and removes members, and its groups decide their roles.",
      }}
      action={
        canManage && (
          <Button variant="outline" disabled={create.isPending || full} onClick={() => create.mutate()}>
            {directory.enabled ? "New token" : "Set up"}
          </Button>
        )
      }
    >
      <Failed error={create.error} />
      {directory.enabled ? (
        <Scim team={team} identity={identity} />
      ) : (
        <p className="border-b border-divider py-3 text-sm text-muted-foreground">
          {sso.oidc?.kind === "google" ? "Off. Google sends no groups at sign-in." : "Off."}
        </p>
      )}
      {directory.error && <p className="border-b border-divider py-3 text-sm text-destructive">{directory.error}</p>}
      {directory.source !== "" && <Groups team={team} identity={identity} />}
      {made && (
        <Dialog open>
          <DialogContent showCloseButton={false}>
            <DialogHeader>
              <DialogTitle>Enter these at your provider</DialogTitle>
            </DialogHeader>
            <OneTimeSecret
              secrets={[
                { label: "SCIM address", value: made.base_url, copyLabel: "Copy address" },
                { label: "Token", value: made.token, copyLabel: "Copy token" },
              ]}
              onDone={() => setMade(undefined)}
            />
          </DialogContent>
        </Dialog>
      )}
    </Section>
  )
}

function Scim({ team, identity }: Props) {
  const save = useSaveIdentity(team.team_id)
  const time = useTimeFormat()
  const [removing, setRemoving] = useState<string>()
  const [stopping, setStopping] = useState(false)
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
      <Row label="Last sync">{directory.synced_at ? time.dateTime(directory.synced_at) : "Not yet"}</Row>
      {canManage && (
        <SettingRow label="Turn off directory sync" description="Everyone stays and becomes an ordinary member.">
          <Button variant="outline" onClick={() => setStopping(true)}>
            Turn off
          </Button>
        </SettingRow>
      )}
      <ConfirmAction
        open={Boolean(removing)}
        onOpenChange={() => setRemoving(undefined)}
        title="Remove this token?"
        description="Your provider can no longer use it."
        action="Remove"
        pending="Removing…"
        mutation={{ mutationFn: () => removeScimToken(team.team_id, removing ?? ""), onSuccess: save }}
      />
      <ConfirmAction
        open={stopping}
        onOpenChange={setStopping}
        title="Turn off directory sync?"
        description="Your provider no longer adds or removes anybody, and the roles of its groups are forgotten."
        action="Turn off"
        pending="Turning off…"
        mutation={{ mutationFn: () => stopScim(team.team_id), onSuccess: save }}
      />
    </>
  )
}

const none = "none"
const roles = [
  { value: none, label: "No role" },
  ...["admin", "billing", "auditor", "member"].map((role) => ({ value: role, label: roleLabels[role] })),
]

/** Which group gives which role. The groups of a sign-in can be entered before anybody in them has come. */
function Groups({ team, identity }: Props) {
  const save = useSaveIdentity(team.team_id)
  const [name, setName] = useState("")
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
  const scim = directory.enabled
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
      {directory.groups.map((group) => (
        <Row key={group.id} label={group.name} htmlFor={`group-${group.id}`}>
          <SimpleSelect
            id={`group-${group.id}`}
            className="w-40 shrink-0"
            value={group.role || none}
            disabled={off}
            onValueChange={(next) => change.mutate({ groups: { [group.id]: next === none ? "" : next } })}
            options={roles}
          />
        </Row>
      ))}
      {scim && !directory.groups.length && (
        <p className="py-3 text-sm text-muted-foreground">Your provider has sent no groups yet.</p>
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
    </>
  )
}
