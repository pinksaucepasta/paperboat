"use client"

import { CaretDownIcon, CheckIcon, CopyIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useEffect, useRef, useState } from "react"
import { toast } from "sonner"
import { useApiQuery, workspacesQuery } from "@/lib/api"
import { useNow } from "@/lib/use-now"
import {
  codeInUse,
  guestsStillIn,
  inviteText,
  rememberCode,
  terminalLink,
  useKnownCode,
  withGuestsStillIn,
} from "@/lib/terminal/invite"
import {
  changeCodeAccess,
  codeAccessQuery,
  policyQuery,
  savePolicy,
  terminalKeys,
  type AccessPolicy,
  type CodeAccess,
} from "@/lib/terminal/queries"
import type { TerminalSession } from "@/lib/terminal/use-terminal-connection"
import { limitOf, typists, undecidedText } from "@/lib/terminal/workspace-policy"
import { setWorkspace } from "@/lib/workspace"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/alert-dialog"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/dropdown-menu"
import { Field, FieldLabel } from "@/components/ui/field"
import { KeptPart } from "@/components/kept"
import { Skeleton } from "@/components/ui/skeleton"
import { useCount } from "@/lib/last-count"
import { Switch } from "@/components/switch"
import { CopyButton, useCopy } from "@/components/copy-button"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { Choice } from "@/components/choice"
import { AccessList } from "@/components/access-list"
import { LoadError } from "@/components/load-error"
import { Label } from "@/components/label"

type Expiry = 3600 | 28800 | 86400
const expiryLabels: Record<Expiry, string> = { 3600: "1 hour", 28800: "8 hours", 86400: "24 hours" }

export function codeIsLive(access: CodeAccess | undefined, now: number) {
  return !!access?.enabled && !!access.expires_at && Date.parse(access.expires_at) > now
}

/**
 * Share works like a meeting invite. With no one named, the link and a code let anyone in, and
 * the code is ready when the dialog opens. Naming people (emails) or the team replaces the code:
 * they sign in instead. Every change applies at once.
 */
export function TerminalShareDialog({
  session,
  attached,
  open,
  onOpenChange,
}: {
  session: TerminalSession
  /** Who the machine says is connected; undefined until it did. */
  attached?: { account_id: string }[]
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Share {session.name}</DialogTitle>
        </DialogHeader>
        <p className="text-sm text-muted-foreground">
          Everyone who joins sees this terminal live, including any secrets shown in it.
        </p>
        {open && <Share session={session} attached={attached} onDone={() => onOpenChange(false)} />}
      </DialogContent>
    </Dialog>
  )
}

/** Whether it can be stopped and whether an invite can be copied. */
const offersOf = (policy: AccessPolicy, code: CodeAccess) => {
  const rules = policy.workspace_policy
  const refused = rules.sharing === "off" || rules.everyone === "none"
  return [
    policy.audience !== "owner" || codeInUse(code),
    !refused && (policy.audience !== "owner" || rules.sharing !== "emails"),
  ]
}

type Audience = { audience: AccessPolicy["audience"]; emails: string[]; typists: string[] }

function Share({
  session,
  attached,
  onDone,
}: {
  session: TerminalSession
  attached?: { account_id: string }[]
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const policy = useApiQuery(policyQuery(session.id))
  const access = useApiQuery(codeAccessQuery(session.id))
  const { data: workspaces } = useApiQuery(workspacesQuery)
  const now = useNow()
  const [confirm, setConfirm] = useState<{ who: string; apply: () => void } | null>(null)

  const save = useMutation({
    mutationFn: async (next: Audience) => {
      const current = queryClient.getQueryData<AccessPolicy>(terminalKeys.policy(session.id)) ?? policy.data!
      const updated = await savePolicy(session.id, current, {
        audience: next.audience,
        teamId: session.owner_team_id,
        emails: next.emails,
        interactive: next.typists,
      })
      queryClient.setQueryData(terminalKeys.policy(session.id), updated)
      // Named people sign in, so the code is switched off rather than left working, with the guests it let in.
      const code = queryClient.getQueryData<CodeAccess>(terminalKeys.code(session.id))
      if (next.audience !== "owner" && codeInUse(code)) {
        const off = await changeCodeAccess(session.id, code, { enabled: false, role: code.role, expiresIn: 3600 })
        queryClient.setQueryData(terminalKeys.code(session.id), off)
      }
    },
    onError: (error) => errorToast("Sharing wasn’t changed", error),
  })

  const stop = useMutation({
    mutationFn: async () => {
      const current = queryClient.getQueryData<AccessPolicy>(terminalKeys.policy(session.id))!
      if (current.audience !== "owner")
        queryClient.setQueryData(
          terminalKeys.policy(session.id),
          await savePolicy(session.id, current, { audience: "owner", emails: [], interactive: [] }),
        )
      const code = queryClient.getQueryData<CodeAccess>(terminalKeys.code(session.id))
      if (codeInUse(code))
        queryClient.setQueryData(
          terminalKeys.code(session.id),
          await changeCodeAccess(session.id, code, { enabled: false, role: code.role, expiresIn: 3600 }),
        )
    },
    onSuccess: () => {
      toast.success("Only you can open this terminal now")
      onDone()
    },
  })

  // The buttons it had: Stop sharing and Copy invite, a bit each.
  const known = policy.data && access.data
  const buttons = useCount(
    "share-buttons",
    known && offersOf(policy.data, access.data).reduce((bits, offered, bit) => bits + (offered ? 1 << bit : 0), 0),
    3,
  )
  if (policy.isPending || access.isPending)
    return (
      <>
        <KeptPart name="share" first={254} />
        <DialogFooter>
          {(buttons & 1) > 0 && (
            <DangerButton className="sm:mr-auto sm:-ml-2.5" disabled>
              Stop sharing
            </DangerButton>
          )}
          <Button variant="secondary" size="lg" onClick={onDone}>
            Done
          </Button>
          {(buttons & 2) > 0 && (
            <Button size="lg" disabled>
              <CopyIcon data-icon="inline-start" />
              Copy invite
            </Button>
          )}
        </DialogFooter>
      </>
    )
  if (policy.isError || access.isError)
    return (
      <LoadError
        what="sharing"
        error={policy.error ?? access.error}
        retry={() => Promise.all([policy.refetch(), access.refetch()])}
      />
    )

  const code = withGuestsStillIn(access.data, attached)
  // While a change is saving, show it as made.
  const saved = policy.data
  const shown: Audience = save.isPending
    ? save.variables
    : {
        audience: saved.audience,
        emails: saved.audience === "specific_emails" ? saved.allowed_emails : [],
        typists: saved.audience === "specific_emails" ? saved.interactive_emails : [],
      }
  const team = session.owner_team_id
    ? (workspaces?.find((workspace) => workspace.id === session.owner_team_id)?.name ?? "your team")
    : undefined

  const rules = saved.workspace_policy
  const policyName = team ? "team policy" : "policy"
  const typing = typists(rules.can_type)
  const teamRights = rules.everyone
    ? `They can watch. Only you can type (${policyName}).`
    : typing === "everyone"
      ? `They can type (${policyName}).`
      : typing
        ? `They can watch. ${typing} can type (${policyName}).`
        : saved.audience === "team" && saved.interactive_emails.length
          ? "They can watch. You and the people you let type can type."
          : "They can watch. Only you can type."
  const shared = shown.audience !== "owner" || codeInUse(code)
  const stopButton = shared && (
    <DangerButton className="sm:mr-auto sm:-ml-2.5" disabled={stop.isPending} onClick={() => stop.mutate()}>
      {stop.isPending ? "Stopping…" : "Stop sharing"}
    </DangerButton>
  )
  if (rules.sharing === "off" || rules.everyone === "none")
    return (
      <>
        <KeptPart name="share">
          <p className="text-sm" data-terminal-share-refused>
            Your{" "}
            <Link
              href="/access"
              className="underline underline-offset-4"
              onClick={() => session.owner_team_id && setWorkspace(session.owner_team_id)}
            >
              policy
            </Link>{" "}
            doesn’t allow sharing {rules.sharing === "off" ? "terminals" : "this terminal"}.
          </p>
        </KeptPart>
        <DialogFooter>
          {stopButton}
          <Button variant="secondary" size="lg" onClick={onDone}>
            Close
          </Button>
        </DialogFooter>
      </>
    )
  const signInOnly = rules.sharing === "emails"

  const setPeople = (emails: string[], typists: string[]) =>
    save.mutate({ audience: emails.length ? "specific_emails" : "owner", emails, typists })

  return (
    <>
      <KeptPart name="share" className="min-w-0 gap-4">
        {team && (
          <Label className="flex items-center justify-between gap-4 text-sm">
            <span>
              Everyone in {team} can join
              <span className="block text-xs text-muted-foreground">{teamRights}</span>
            </span>
            <Switch
              checked={shown.audience === "team"}
              disabled={save.isPending}
              onCheckedChange={(on) => save.mutate({ audience: on ? "team" : "owner", emails: [], typists: [] })}
            />
          </Label>
        )}

        {shown.audience !== "team" && (
          <AccessList
            entries={shown.emails}
            disabled={save.isPending}
            onChange={(emails) =>
              setPeople(
                emails,
                shown.typists.filter((entry) => emails.includes(entry)),
              )
            }
            hint={
              shown.emails.length
                ? "Only these people can join, after signing in."
                : signInOnly
                  ? `Only people you add can join, after signing in (${policyName}).`
                  : "Leave empty to let anyone with the link and code join."
            }
            rowAction={(email) => (
              <RoleMenu
                value={shown.typists.includes(email) ? "interactive" : "viewer"}
                limit={limitOf(rules, email)}
                policyName={policyName}
                disabled={email.startsWith("*@") || save.isPending}
                onChange={(role) => {
                  const typists =
                    role === "interactive"
                      ? [...shown.typists, email]
                      : shown.typists.filter((entry) => entry !== email)
                  if (role === "interactive") setConfirm({ who: email, apply: () => setPeople(shown.emails, typists) })
                  else setPeople(shown.emails, typists)
                }}
              />
            )}
            rowNote={(entry) => undecidedText(rules, entry, policyName)}
            whenEmpty={
              !signInOnly && (
                <JoiningInfo
                  session={session}
                  access={code}
                  attached={attached}
                  watchOnly={rules.everyone === "viewer" ? policyName : undefined}
                  now={now}
                  onConfirm={setConfirm}
                />
              )
            }
          />
        )}
      </KeptPart>

      <DialogFooter>
        {stopButton}
        <Button variant="secondary" size="lg" onClick={onDone}>
          Done
        </Button>
        {(shown.audience !== "owner" || !signInOnly) && (
          <InviteButton session={session} access={shown.audience === "owner" ? code : undefined} now={now} />
        )}
      </DialogFooter>

      <AlertDialog open={!!confirm} onOpenChange={(next) => !next && setConfirm(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Let them type?</AlertDialogTitle>
            <AlertDialogDescription>
              {confirm?.who} will be able to run commands on {session.target.name} as you.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={() => {
                confirm?.apply()
                setConfirm(null)
              }}
            >
              Allow typing
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}

function RoleMenu({
  value,
  limit,
  policyName,
  disabled,
  onChange,
}: {
  value: CodeAccess["role"]
  /** What the policy leaves this person: only watching, or nothing. */
  limit: "" | "viewer" | "none"
  policyName: string
  disabled?: boolean
  onChange: (role: CodeAccess["role"]) => void
}) {
  if (limit === "none") return <span className="text-xs text-muted-foreground">can’t join ({policyName})</span>
  const shown = limit || value
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        disabled={disabled}
        className="inline-flex items-center gap-1 rounded-sm text-xs text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 disabled:pointer-events-none"
      >
        {shown === "interactive" ? "can type" : "can watch"}
        {!disabled && <CaretDownIcon className="size-3" />}
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-max min-w-36">
        <DropdownMenuRadioGroup value={shown} onValueChange={(next) => onChange(next as CodeAccess["role"])}>
          <DropdownMenuRadioItem value="viewer">Can watch</DropdownMenuRadioItem>
          <DropdownMenuRadioItem value="interactive" disabled={limit === "viewer"}>
            Can type{limit === "viewer" && ` (off in the ${policyName})`}
          </DropdownMenuRadioItem>
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/**
 * The link and code, ready when Share opens: a code is made if there's none, and one made in
 * another browser (which can't be shown here) is replaced, unless guests are using it.
 */
function JoiningInfo({
  session,
  access,
  attached,
  watchOnly,
  now,
  onConfirm,
}: {
  session: TerminalSession
  access: CodeAccess
  attached?: { account_id: string }[]
  /** The policy that lets nobody else type. */
  watchOnly?: string
  now: number
  onConfirm: (confirm: { who: string; apply: () => void }) => void
}) {
  const queryClient = useQueryClient()
  const live = codeIsLive(access, now)
  const code = useKnownCode(session.id, access)
  const [expiresIn, setExpiresIn] = useState<Expiry>(28800)

  const change = useMutation({
    mutationFn: (next: { reset?: boolean; role?: CodeAccess["role"]; expiresIn?: Expiry; confirm?: boolean }) => {
      const current = queryClient.getQueryData<CodeAccess>(terminalKeys.code(session.id)) ?? access
      return changeCodeAccess(session.id, current, {
        enabled: true,
        reset: next.reset,
        role: next.role ?? current.role,
        expiresIn: next.expiresIn ?? expiresIn,
        confirmControl: next.confirm,
      })
    },
    onSuccess: (updated) => {
      // Cache first, so nothing renders the new code against the old state.
      queryClient.setQueryData(terminalKeys.code(session.id), { ...updated, code: undefined })
      if (updated.code) rememberCode(session.id, updated.code, updated.generation, updated.expires_at)
    },
  })

  // Ready on open: make a code, or replace an unshowable one, unless guests would be disconnected by it. Once per dialog.
  const prepared = useRef(false)
  useEffect(() => {
    if (prepared.current || now === 0 || access.guests.length > 0) return
    if (!live) {
      prepared.current = true
      change.mutate({ role: "viewer" })
    } else if (!code) {
      prepared.current = true
      change.mutate({ reset: true, role: watchOnly ? "viewer" : undefined })
    }
  }, [live, code, access.guests.length, now, change, watchOnly])

  const guests = access.guests.length
  const joined = guestsStillIn(access, attached)
  // A new role or expiry means a new code (the server rotates it), which drops current guests.
  const rotate = (next: { role?: CodeAccess["role"]; expiresIn?: Expiry }) => {
    if (next.expiresIn) setExpiresIn(next.expiresIn)
    const role = watchOnly ? "viewer" : (next.role ?? access.role)
    const apply = () => change.mutate({ reset: true, role, expiresIn: next.expiresIn, confirm: role === "interactive" })
    if (role === "interactive" && access.role !== "interactive") onConfirm({ who: "Anyone with the code", apply })
    else apply()
  }

  const hours = live ? Math.round((Date.parse(access.expires_at!) - now) / 3_600_000) : 0
  return (
    <div className="flex min-w-0 flex-col gap-1 rounded-lg bg-surface px-4 py-3">
      <CopyField label="Link" value={terminalLink(session.id, true)} />
      <div className="flex h-10 min-w-0 items-center gap-3">
        <span className="w-10 shrink-0 text-xs text-muted-foreground">Code</span>
        {code && live ? (
          <>
            <span className="min-w-0 flex-1 truncate font-mono text-lg tracking-[0.15em] sm:tracking-[0.2em]">
              {code}
            </span>
            <CopyButton value={code} label="Copy code" />
          </>
        ) : change.isError ? (
          <span className="min-w-0 flex-1 truncate text-xs text-destructive">
            <ErrorMessage error={change.error} />
          </span>
        ) : guests > 0 && !change.isPending ? (
          <>
            <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">
              {live ? "Made in another browser" : "Nobody new can join"}
            </span>
            <Button
              variant="outline"
              disabled={change.isPending}
              onClick={() => change.mutate({ reset: true, role: watchOnly ? "viewer" : undefined })}
            >
              {change.isPending ? "Creating…" : "New code"}
            </Button>
          </>
        ) : (
          <Skeleton className="h-5 w-28" />
        )}
      </div>
      <div className="grid grid-cols-2 gap-3">
        <Field className="min-w-0 gap-1.5">
          <FieldLabel>Guests</FieldLabel>
          <Choice
            field
            name="guest-role"
            title="Guests"
            value={watchOnly ? "viewer" : access.role}
            disabled={change.isPending}
            options={[
              { value: "viewer", label: "Can watch" },
              {
                value: "interactive",
                label: "Can type",
                detail: watchOnly && `Off in the ${watchOnly}`,
                disabled: !!watchOnly,
              },
            ]}
            onChange={(role) => rotate({ role: role as CodeAccess["role"] })}
          />
        </Field>
        <Field className="min-w-0 gap-1.5">
          <FieldLabel>New people can join for</FieldLabel>
          <Choice
            field
            name="guest-expiry"
            title="New people can join for"
            value={String(expiresIn)}
            label={hours > 0 ? (hours === 1 ? "About an hour" : `${hours} more hours`) : expiryLabels[expiresIn]}
            disabled={change.isPending}
            options={([3600, 28800, 86400] as const).map((value) => ({
              value: String(value),
              label: expiryLabels[value],
            }))}
            onChange={(value) => rotate({ expiresIn: Number(value) as Expiry })}
          />
        </Field>
      </div>
      {joined.length > 0 && (
        <p className="text-xs wrap-anywhere text-muted-foreground" data-sentence>
          {live ? "Joined" : "Still in"}: {joined.map((guest) => guest.display_name).join(", ")}. A new code or stopping
          disconnects them.
        </p>
      )}
    </div>
  )
}

function CopyField({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex h-8 min-w-0 items-center gap-3">
      <span className="w-10 shrink-0 text-xs text-muted-foreground">{label}</span>
      <span className="min-w-0 flex-1 truncate font-mono text-xs">{value}</span>
      <CopyButton value={value} label={`Copy ${label.toLowerCase()}`} />
    </div>
  )
}

/** The dialog's one main action. With `access` anyone may join, so the invite carries the code; named people and teams sign in, so the link is all they need. */
function InviteButton({ session, access, now }: { session: TerminalSession; access?: CodeAccess; now: number }) {
  const code = useKnownCode(session.id, access)
  const { copied, copy } = useCopy(
    access ? inviteText(session, code, access.expires_at) : inviteText(session),
    "Invite copied",
  )
  return (
    <Button size="lg" disabled={access && (!code || !codeIsLive(access, now))} onClick={copy}>
      {copied ? <CheckIcon data-icon="inline-start" /> : <CopyIcon data-icon="inline-start" />}
      Copy invite
    </Button>
  )
}
