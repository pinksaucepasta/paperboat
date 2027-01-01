"use client"

import { CheckIcon, LinkIcon, XIcon } from "@phosphor-icons/react"
import { useAllPages } from "@/lib/paging"
import { useState } from "react"
import { toast } from "sonner"
import { ActionDialog } from "@/components/action-dialog"
import { ChoiceField, TextField } from "@/components/fields"
import { teamName } from "@/components/links"
import { copyAction, type DialogControl, type RowAction } from "@/components/row-menu"
import { operatorAction, useApiQuery, type ActionHeaders, type Data, type Schemas } from "@/lib/api"

// Only on a server with its own accounts: inviting a person, a link for a forgotten password, and a team made for someone.

type Link = { url?: string; mailed: boolean; expires_at: string }

const none = "none"
const isEmail = (text: string) => /^[^@\s]+@[^@\s]+$/.test(text)

/** A link is shown once, to copy. An invitation's is shown when it was mailed too. */
const linkSecrets = (label: string) => (link: Link) => (link.url ? [{ label, value: link.url }] : [])
const inviteSecrets = (to: string) => (link: Link) =>
  linkSecrets(link.mailed ? `Sent to ${to}, you can also copy the link` : `Mail is off, send it to ${to}`)(link)
const mailed = (link: Link) => {
  if (link.mailed) toast.success("Sent to their email")
}

export function InvitePerson(control: DialogControl) {
  const [email, setEmail] = useState("")
  const [team, setTeam] = useState(none)
  const teams = useAllPages<Schemas["OperatorTeam"]>("/v1/admin/teams?state=active").data ?? []
  const to = email.trim()
  return (
    <ActionDialog<Link>
      {...control}
      title="Invite a person"
      target="users"
      submitLabel="Invite"
      pendingLabel="Inviting…"
      valid={isEmail(to)}
      run={(h) =>
        operatorAction("POST", "/v1/admin/users/invitations", h, {
          email: to,
          ...(team !== none && { team_id: team, role: "member" }),
        })
      }
      secrets={inviteSecrets(to)}
      onDone={mailed}
    >
      <TextField label="Email" type="email" autoComplete="off" value={email} onChange={setEmail} />
      <ChoiceField
        label="Team"
        value={team}
        onChange={setTeam}
        options={[
          { value: none, label: "No team" },
          ...teams.map((each) => ({ value: each.id, label: teamName(each) })),
        ]}
      />
    </ActionDialog>
  )
}

/** What an admin does with somebody they invited who has not accepted yet. */
export const invitationActions = (i: Schemas["OperatorInvitation"]): RowAction[] => [
  copyAction("email", i.email),
  {
    key: "link",
    label: "New link",
    icon: LinkIcon,
    dialog: (c) => (
      <ActionDialog<Link>
        {...c}
        title={`New link for ${i.email}`}
        description="The link works once. The old one stops working."
        target="users"
        submitLabel="Make the link"
        pendingLabel="Making the link…"
        run={(h) =>
          operatorAction("POST", "/v1/admin/users/invitations", h, {
            email: i.email,
            team_id: i.team_id,
          })
        }
        secrets={inviteSecrets(i.email)}
        onDone={mailed}
      />
    ),
  },
  {
    key: "revoke",
    label: "Revoke",
    icon: XIcon,
    destructive: true,
    dialog: (c) => (
      <ActionDialog
        {...c}
        title={`Revoke the invitation for ${i.email}?`}
        description="The link stops working. You can invite them again."
        target={i.id}
        destructive
        submitLabel="Revoke"
        pendingLabel="Revoking…"
        run={(h) => operatorAction("DELETE", `/v1/admin/users/invitations/${encodeURIComponent(i.id)}`, h)}
      />
    ),
  },
]

export function ResetLink({ id, name, ...control }: { id: string; name: string } & DialogControl) {
  return (
    <ActionDialog<Link>
      {...control}
      title={`New password for ${name}?`}
      description="The link works once, for 20 minutes."
      target={id}
      submitLabel="Make a reset link"
      pendingLabel="Making a reset link…"
      run={(h) => operatorAction("POST", `/v1/admin/users/${encodeURIComponent(id)}/reset-link`, h)}
      secrets={linkSecrets(`Mail is off, send it to ${name}`)}
      onDone={mailed}
    />
  )
}

export function ConfirmEmail({ id, email, ...control }: { id: string; email: string } & DialogControl) {
  return (
    <ActionDialog
      {...control}
      title={`Confirm ${email}?`}
      description="Only do this if you know the address is theirs. Links shared with this address, or with everyone at its domain, then open for them."
      target={id}
      submitLabel="Confirm email"
      pendingLabel="Confirming email…"
      run={(h) => operatorAction("POST", `/v1/admin/users/${encodeURIComponent(id)}/confirm-email`, h)}
    />
  )
}

/** What an admin does with somebody who made an account by themselves. */
export const waitingActions = (id: string, name: string): RowAction[] => [
  {
    key: "approve",
    label: "Approve",
    icon: CheckIcon,
    dialog: (c) => (
      <ActionDialog
        {...c}
        title={`Approve ${name}?`}
        description="They can sign in from now on."
        target={id}
        submitLabel="Approve"
        pendingLabel="Approving…"
        run={(h) => operatorAction("POST", `/v1/admin/users/${encodeURIComponent(id)}/approve`, h)}
      />
    ),
  },
  {
    key: "decline",
    label: "Decline",
    icon: XIcon,
    destructive: true,
    dialog: (c) => (
      <ActionDialog
        {...c}
        title={`Decline ${name}?`}
        description="Their account is deleted and the email is free again."
        target={id}
        destructive
        submitLabel="Decline"
        pendingLabel="Declining…"
        run={(h) => operatorAction("POST", `/v1/admin/users/${encodeURIComponent(id)}/decline`, h)}
      />
    ),
  },
]

/** The server does some of them each time. Its first answer names the moment, so whoever signs up meanwhile goes on waiting. */
export async function everybodyWaiting(what: "approve" | "decline", h: Omit<ActionHeaders, "target">) {
  let answer: { waiting: number; before?: string } = { waiting: 0 }
  do {
    const { before } = answer
    answer = await operatorAction("POST", `/v1/admin/users/${what}-waiting`, { ...h, target: "users" }, { before })
  } while (answer.waiting > 0)
}

export function DeclineWaiting(control: DialogControl) {
  return (
    <ActionDialog
      {...control}
      title="Decline everybody who waits?"
      description="Their accounts are deleted and the emails are free again."
      target="users"
      destructive
      submitLabel="Decline all"
      pendingLabel="Declining…"
      run={(h) => everybodyWaiting("decline", h)}
    />
  )
}

export function NewTeam(control: DialogControl) {
  const [name, setName] = useState("")
  const [email, setEmail] = useState("")
  const owner = email.trim().toLowerCase()
  const found = useApiQuery<Data<"/v1/admin/accounts">>(
    ["accounts", "owner", owner],
    isEmail(owner) ? `/v1/admin/accounts?q=${encodeURIComponent(owner)}` : null,
  )
  const account = found.data?.items.find(
    (each) => each.primary_email.toLowerCase() === owner && each.status === "active",
  )
  const unknown = isEmail(owner) && found.data !== undefined && !account
  return (
    <ActionDialog
      {...control}
      title="Create a team"
      target="teams"
      submitLabel="Create"
      pendingLabel="Creating…"
      valid={name.trim() !== "" && Boolean(account)}
      run={(h) => operatorAction("POST", "/v1/admin/teams", h, { name: name.trim(), owner_user_id: account!.id })}
    >
      <TextField label="Name" maxLength={63} autoComplete="off" value={name} onChange={setName} />
      <TextField
        label="Owner’s email"
        type="email"
        autoComplete="off"
        value={email}
        onChange={setEmail}
        wrong={unknown}
        hint={unknown ? "No active user has this email." : undefined}
      />
    </ActionDialog>
  )
}
