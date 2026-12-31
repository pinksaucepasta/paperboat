"use client"

import { StatusDot, WithDot } from "@/components/status-dot"
import { HoverTip } from "@/components/hover-tip"
import { ArrowSquareOutIcon, CheckCircleIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { ApiError, useApiQuery } from "@/lib/api"
import {
  identityQuery,
  oidcNames,
  openPortal,
  providerName,
  setExempt,
  updateDirectory,
  updateSso,
  type PortalIntent,
  type SsoChange,
  type SsoReview,
  type TeamIdentity,
} from "@/lib/identity"
import { agentName } from "@/lib/mcp-agents"
import { roleLabels, type Team } from "@/lib/teams"
import { useTimeFormat } from "@/lib/use-time-format"
import { copyShown, CopyText } from "@/components/copy-button"
import { MemberPicker } from "@/components/member-picker"
import { SimpleSelect } from "@/components/select"
import { Row, Section, SettingRow } from "@/components/section"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/alert-dialog"
import { Badge } from "@/components/ui/badge"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/switch"
import { ErrorMessage } from "@/components/error-reference"

/**
 * Team → Security: how members sign in at the company (setting it up has its own page, company-setup.tsx), who has to and
 * for how long it counts, and directory sync (which groups give which role).
 */
export function TeamSecurity({
  team,
  names,
  canManageBilling,
}: {
  team: Team
  names: Map<string, string>
  canManageBilling: boolean
}) {
  const identity = useApiQuery(identityQuery(team.team_id))
  if (identity.isPending) return <SecuritySkeleton />
  if (identity.isError)
    return <LoadError what="security settings" error={identity.error} retry={() => identity.refetch()} />
  const data = identity.data
  if (!data.paid)
    return <NeedsBilling canManageBilling={canManageBilling}>Company sign-in needs a paid plan.</NeedsBilling>
  return (
    <div className="flex flex-col gap-10">
      <CompanySignIn team={team} identity={data} names={names} />
      <Directory team={team} identity={data} />
    </div>
  )
}

/** What is missing, and where it is bought. */
export function NeedsBilling({ canManageBilling, children }: { canManageBilling: boolean; children: React.ReactNode }) {
  return (
    <p className="rounded-lg bg-surface px-4 py-3 text-sm text-muted-foreground">
      {children}{" "}
      {canManageBilling ? (
        <Link href="/billing" className="text-foreground underline underline-offset-4">
          Open Billing
        </Link>
      ) : (
        "Ask the owner or a billing admin."
      )}
    </p>
  )
}

function usePortal(team: string) {
  return useMutation({
    mutationFn: (intent: PortalIntent) => openPortal(team, intent),
    // The Admin Portal is WorkOS's page; a new tab keeps the console where it was.
    onSuccess: ({ url }) => window.open(url, "_blank", "noopener"),
  })
}

export function useSaveIdentity(team: string) {
  const queryClient = useQueryClient()
  return (next: TeamIdentity) => queryClient.setQueryData(identityQuery(team).queryKey, next)
}

export function PortalButton({
  team,
  intent,
  children,
}: {
  team: string
  intent: PortalIntent
  children: React.ReactNode
}) {
  const portal = usePortal(team)
  return (
    <span className="flex items-center gap-2">
      {portal.isError && (
        <span className="text-xs text-destructive">
          <ErrorMessage error={portal.error} />
        </span>
      )}
      <Button variant="outline" disabled={portal.isPending} onClick={() => portal.mutate(intent)}>
        {children}
        <ArrowSquareOutIcon data-icon="inline-start" />
      </Button>
    </span>
  )
}

export function State({ ok, children }: { ok: boolean; children: React.ReactNode }) {
  return (
    <span className="inline-flex items-center gap-1.5">
      {ok ? (
        <CheckCircleIcon weight="fill" className="size-4 text-success" />
      ) : (
        <WarningCircleIcon weight="fill" className="size-4 text-amber-500" />
      )}
      {children}
    </span>
  )
}

export const ready = (state: string) => state === "active" || state === "verified" || state === "linked"
export const domainStates: Record<string, string> = {
  verified: "Verified",
  pending: "Waiting for DNS",
  failed: "Couldn’t be verified",
}

const hour = 3600
const requireAbout = "Members reach the team only after signing in at your company, except those you exempt."
const joinAbout = "People from your verified domains become members the first time they sign in."
const privateAbout = "Members may connect your company to a Paperboat account with another email address."

/** The sections, their titles and settings as they load, with placeholders for the values. */
function SecuritySkeleton() {
  const value = <Skeleton className="my-0.5 h-4 w-32" />
  const toggle = <Switch disabled aria-hidden tabIndex={-1} />
  return (
    <div className="flex flex-col gap-10">
      <Section title="Company sign-in">
        <Row label="Identity provider">{value}</Row>
        <Row label="Email domains">{value}</Row>
        <SettingRow label="Require SSO" description={requireAbout}>
          {toggle}
        </SettingRow>
        <SettingRow label="Join on first sign-in" description={joinAbout}>
          {toggle}
        </SettingRow>
        <Row label="Session length">{value}</Row>
      </Section>
      <Section title="Directory sync">
        <Row label="Directory">{value}</Row>
        <Row label="Last sync">{value}</Row>
      </Section>
    </div>
  )
}

const sessionChoices = [hour, 8 * hour, 24 * hour, 7 * 24 * hour, 30 * 24 * hour]
const sessionLabel = (seconds: number) =>
  seconds % (24 * hour) === 0
    ? `${seconds / (24 * hour)} ${seconds === 24 * hour ? "day" : "days"}`
    : `${seconds / hour} ${seconds === hour ? "hour" : "hours"}`

type Review = { list: SsoReview; asked: SsoChange }

function CompanySignIn({ team, identity, names }: { team: Team; identity: TeamIdentity; names: Map<string, string> }) {
  const save = useSaveIdentity(team.team_id)
  const sso = identity.sso
  const [review, setReview] = useState<Review>()
  const change = useMutation({
    mutationFn: (next: SsoChange) => updateSso(team.team_id, next),
    onSuccess: (next) => {
      setReview(undefined)
      save(next)
    },
    onError: (error, asked) => {
      // Locking people out first lists them; the same request with the digest confirms.
      if (error instanceof ApiError && error.code === "sso_review_required")
        setReview({ list: error.details as SsoReview, asked })
    },
  })
  const connected = sso.kind !== ""
  const sessions = [...new Set([...sessionChoices, sso.session_seconds])]
    .filter((seconds) => seconds >= sso.session_min_seconds && seconds <= sso.session_max_seconds)
    .sort((a, b) => a - b)
  const failed = change.isError && !(change.error instanceof ApiError && change.error.code === "sso_review_required")
  const off = !identity.can_manage || change.isPending
  const verified = sso.domains.filter((domain) => ready(domain.state)).map((domain) => domain.domain)

  return (
    <Section
      title="Company sign-in"
      action={
        identity.can_manage && (
          <Button
            variant="outline"
            nativeButton={false}
            render={<Link href={`/team/sign-in?team=${encodeURIComponent(team.team_id)}`} />}
          >
            {connected || sso.oidc_untested ? "Edit" : "Set up"}
          </Button>
        )
      }
    >
      <Row label="Identity provider">
        <Provider identity={identity} />
      </Row>
      <Row label="Email domains">
        {verified.length ? (
          <span title={verified.join(", ")}>{verified.join(", ")}</span>
        ) : (
          <span className="text-muted-foreground">None verified</span>
        )}
      </Row>
      {connected && (
        <Row label="Your team’s link">
          <CopyText value={sso.sign_in_url} className={copyShown} />
        </Row>
      )}
      <Toggle
        label="Require SSO"
        description={requireAbout}
        checked={sso.required}
        disabled={off || (!sso.required && !connected)}
        onChange={(required) => change.mutate({ required })}
      />
      {sso.kind === "oidc" && (
        <Toggle
          label="Allow private accounts"
          description={privateAbout}
          checked={sso.allow_private_accounts}
          disabled={off}
          onChange={(allow_private_accounts) => change.mutate({ allow_private_accounts })}
        />
      )}
      <Toggle
        label="Join on first sign-in"
        description={joinAbout}
        checked={sso.jit}
        disabled={off}
        onChange={(jit) => change.mutate({ jit })}
      />
      <Row label="Session length" htmlFor="sso-session">
        <SimpleSelect
          id="sso-session"
          name="session_seconds"
          className="w-40 shrink-0"
          value={String(sso.session_seconds)}
          disabled={off}
          onValueChange={(next) => change.mutate({ session_seconds: Number(next) })}
          options={sessions.map((seconds) => ({ value: String(seconds), label: sessionLabel(seconds) }))}
        />
      </Row>
      {failed && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={change.error} />
        </p>
      )}
      <Exemptions team={team} identity={identity} names={names} />
      {review && (
        <ReviewDialog
          review={review}
          names={names}
          pending={change.isPending}
          onClose={() => setReview(undefined)}
          onConfirm={() => change.mutate({ ...review.asked, confirm: review.list.digest })}
        />
      )}
    </Section>
  )
}

/** How members sign in now, and that newer settings wait for their test. */
function Provider({ identity: { sso } }: { identity: TeamIdentity }) {
  if (sso.oidc_untested)
    return (
      <State ok={false}>
        {oidcNames[sso.oidc_untested.kind]} {sso.oidc ? "changes wait for a test" : "waits for a test"}
      </State>
    )
  const active = sso.oidc
    ? [oidcNames[sso.oidc.kind]]
    : sso.connections.filter((connection) => ready(connection.state)).map((connection) => providerName(connection.type))
  if (!active.length) return <span className="text-muted-foreground">Not set up</span>
  return (
    <WithDot capitals dot={<HoverTip label="Active" content={<StatusDot online />} />}>
      {active.join(", ")}
    </WithDot>
  )
}

/** Who loses access, before it happens. */
function ReviewDialog({
  review: { list, asked },
  names,
  pending,
  onClose,
  onConfirm,
}: {
  review: Review
  names: Map<string, string>
  pending: boolean
  onClose: () => void
  onConfirm: () => void
}) {
  const requires = asked.required === true
  const who = (entry: { account_id: string; email: string }) => names.get(entry.account_id) ?? entry.email
  const { members, access } = list
  return (
    <AlertDialog open onOpenChange={(open) => !open && !pending && onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{requires ? "Require SSO?" : "Stop allowing private accounts?"}</AlertDialogTitle>
        </AlertDialogHeader>
        <div className="flex max-h-72 flex-col gap-4 overflow-y-auto text-sm">
          {members.length > 0 && (
            <div className="flex flex-col gap-1">
              <p className="text-muted-foreground">
                {requires
                  ? "No access until they sign in at your company:"
                  : "No access until they sign in with a work account:"}
              </p>
              <ul>
                {members.map((member) => (
                  <li key={member.account_id} className="truncate py-0.5">
                    {who(member)}
                  </li>
                ))}
              </ul>
            </div>
          )}
          {access.length > 0 && (
            <div className="flex flex-col gap-1">
              <p className="text-muted-foreground">Stop until their owner approves them:</p>
              <ul>
                {access.map((entry) => (
                  <li key={entry.kind + entry.id} className="flex justify-between gap-4 py-0.5">
                    <span className="min-w-0 truncate">
                      {entry.kind === "token"
                        ? `API token ${entry.name}`
                        : `AI agent ${agentName({ client_name: entry.name })}`}
                    </span>
                    <span className="min-w-0 truncate text-muted-foreground">{who(entry)}</span>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
        <AlertDialogFooter>
          <AlertDialogCancel disabled={pending}>Cancel</AlertDialogCancel>
          <AlertDialogAction disabled={pending} onClick={onConfirm}>
            {pending ? "Saving…" : requires ? "Require SSO" : "Stop allowing"}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

function Toggle({
  label,
  description,
  checked,
  disabled,
  onChange,
}: {
  label: string
  description: string
  checked: boolean
  disabled: boolean
  onChange: (value: boolean) => void
}) {
  return (
    <SettingRow label={label} description={description}>
      <Switch aria-label={label} checked={checked} disabled={disabled} onCheckedChange={onChange} />
    </SettingRow>
  )
}

/** Up to `exempt_max` members may still sign in without SSO (break-glass access). */
function Exemptions({ team, identity, names }: { team: Team; identity: TeamIdentity; names: Map<string, string> }) {
  const save = useSaveIdentity(team.team_id)
  const exempt = identity.sso.exempt
  const change = useMutation({
    mutationFn: ({ account, on }: { account: string; on: boolean }) => setExempt(team.team_id, account, on),
    onSuccess: save,
  })
  const others = team.members.filter((member) => member.active && !exempt.includes(member.account_id))
  const name = (account: string) => names.get(account) ?? account
  return (
    <div className="flex flex-col gap-2 border-b border-divider py-3 text-sm">
      <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2">
        <div className="flex flex-1 basis-60 flex-col gap-0.5">
          <span>Exempt from SSO</span>
          <span className="text-xs text-muted-foreground">
            Up to {identity.sso.exempt_max} members who reach the team without it, for when the identity provider is
            down.
          </span>
        </div>
        {identity.can_manage && exempt.length < identity.sso.exempt_max && others.length > 0 && (
          <div className="w-48 shrink-0">
            <MemberPicker
              team={team.team_id}
              placeholder="Add a member"
              name={(member) => name(member.account_id)}
              without={exempt}
              onPick={(member) => change.mutate({ account: member.account_id, on: true })}
            />
          </div>
        )}
      </div>
      {exempt.map((account) => (
        <div key={account} className="flex items-center justify-between gap-4 pl-1">
          <span>{name(account)}</span>
          {identity.can_manage && (
            <Button variant="outline" disabled={change.isPending} onClick={() => change.mutate({ account, on: false })}>
              Remove
            </Button>
          )}
        </div>
      ))}
      {change.isError && (
        <span className="text-xs text-destructive">
          <ErrorMessage error={change.error} />
        </span>
      )}
    </div>
  )
}

const groupRoles = ["admin", "billing", "auditor", "member"]

function Directory({ team, identity }: { team: Team; identity: TeamIdentity }) {
  const save = useSaveIdentity(team.team_id)
  const time = useTimeFormat()
  const directory = identity.directory
  const change = useMutation({
    mutationFn: ({ roles, mappedOnly }: { roles: Record<string, string>; mappedOnly: boolean }) =>
      updateDirectory(team.team_id, roles, mappedOnly),
    onSuccess: save,
  })
  const current = Object.fromEntries(directory.groups.map((group) => [group.id, group.role]))
  return (
    <Section
      title="Directory sync"
      info={{
        title: "Directory sync",
        body: "Your company directory adds and removes members, and its groups decide their roles.",
      }}
      action={
        identity.can_manage && (
          <PortalButton team={team.team_id} intent="dsync">
            {directory.directory ? "Edit directory" : "Connect a directory"}
          </PortalButton>
        )
      }
    >
      {!directory.directory ? (
        <p className="py-3 text-sm text-muted-foreground">No directory connected.</p>
      ) : (
        <>
          <Row label="Directory">
            <span className="flex items-center gap-2">
              <WithDot
                capitals
                dot={
                  <HoverTip
                    label={!directory.error && ready(directory.directory.state) ? "Connected" : "Not connected"}
                    content={<StatusDot online={!directory.error && ready(directory.directory.state)} warn />}
                  />
                }
              >
                {providerName(directory.directory.type)}
              </WithDot>
              · {directory.users} {directory.users === 1 ? "person" : "people"}
            </span>
          </Row>
          <Row label="Last sync">{directory.synced_at ? time.dateTime(directory.synced_at) : "Not yet"}</Row>
          {directory.error && (
            <p className="border-b border-divider py-3 text-sm text-destructive">{directory.error}</p>
          )}
          <Toggle
            label="Only people in mapped groups"
            description="Only members of a group below that gives a role join the team."
            checked={directory.mapped_only}
            disabled={!identity.can_manage || change.isPending}
            onChange={(mappedOnly) => change.mutate({ roles: current, mappedOnly })}
          />
          {directory.groups.length ? (
            directory.groups.map((group) => (
              <Row key={group.id} label={group.name} htmlFor={`group-${group.id}`}>
                <SimpleSelect
                  id={`group-${group.id}`}
                  className="w-40 shrink-0"
                  value={group.role || "none"}
                  disabled={!identity.can_manage || change.isPending}
                  onValueChange={(next) =>
                    change.mutate({
                      roles: { ...current, [group.id]: next === "none" ? "" : next },
                      mappedOnly: directory.mapped_only,
                    })
                  }
                  options={[
                    { value: "none", label: "No role" },
                    ...groupRoles.map((role) => ({ value: role, label: roleLabels[role] })),
                  ]}
                />
              </Row>
            ))
          ) : (
            <p className="py-3 text-sm text-muted-foreground">The directory has no groups yet.</p>
          )}
          {change.isError && (
            <p className="py-2 text-sm text-destructive">
              <ErrorMessage error={change.error} />
            </p>
          )}
        </>
      )}
      {directory.directory && (
        <span className="pt-2 text-xs text-muted-foreground">
          <Badge variant="outline" className="mr-1.5 font-normal">
            Managed by directory
          </Badge>
          members change role or leave only through the directory.
        </span>
      )}
    </Section>
  )
}
