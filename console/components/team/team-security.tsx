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
  updateSso,
  type PortalIntent,
  type SsoChange,
  type SsoReview,
  type TeamIdentity,
} from "@/lib/identity"
import { agentName } from "@/lib/mcp-agents"
import { type Team } from "@/lib/teams"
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
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/switch"
import { ErrorMessage } from "@/components/error-reference"
import { useKeptHeight } from "@/components/kept"
import { SetupLink, setupLinkAbout } from "@/components/team/setup-link"
import { TextSkeleton } from "@/components/skeletons"
import { useCount } from "@/lib/last-count"
import { LoadingLog } from "@/components/team/directory-log"
import { TeamDirectory } from "@/components/team/team-directory"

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
  useShape(identity.data)
  if (identity.isPending) return <SecuritySkeleton />
  if (identity.isError)
    return <LoadError what="security settings" error={identity.error} retry={() => identity.refetch()} />
  const data = identity.data
  if (!data.paid)
    return <NeedsBilling canManageBilling={canManageBilling}>Company sign-in needs a paid plan.</NeedsBilling>
  return (
    <div className="flex flex-col gap-10">
      <CompanySignIn team={team} identity={data} names={names} />
      {data.can_manage && <SetupLink team={team.team_id} link={data.setup_link} />}
      <TeamDirectory team={team} identity={data} />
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
export const mappedAbout = "Only members of a group below that gives a role join the team."
export const directoryAbout = {
  title: "Directory sync",
  body: "Your company’s provider adds and removes members, and its groups decide their roles.",
}
const requireAbout = "Members reach the team only after signing in at your company, except those you exempt."
const joinAbout = "People from your verified domains become members the first time they sign in."
const privateAbout = "Members may connect your company to a Paperboat account with another email address."

/** What this page has, for its next loading; `directory` is 1 for SCIM and 2 for Google. */
function useShape(identity?: TeamIdentity) {
  const { sso, directory } = identity ?? {}
  const flag = (value: unknown) => identity && Number(Boolean(value))
  return {
    paid: useCount("paid", flag(identity?.paid), 1) === 1,
    manage: useCount("manage", flag(identity?.can_manage), 1) === 1,
    connected: useCount("connected", flag(sso?.kind)) === 1,
    oidc: useCount("oidc", flag(sso?.kind === "oidc")) === 1,
    link: useCount("setup-link", flag(identity?.setup_link)) === 1,
    exempt: useCount("exempt", sso?.exempt.length),
    directory: useCount("directory", directory && (!directory.enabled ? 0 : directory.google ? 2 : 1)),
    tokens: useCount("tokens", directory?.tokens.length),
    groups: useCount("groups", directory?.groups.filter((group) => group.role).length),
    others: useCount("others", flag(directory?.source && directory.groups.some((group) => !group.role))) === 1,
  }
}

/** The sections, their titles and settings as they load, with placeholders for the values. */
export function SecuritySkeleton() {
  const has = useShape()
  const [, linkHeight = 0] = useKeptHeight("link", false)
  const wraps = linkHeight > 50
  const value = <TextSkeleton className="w-32" />
  const toggle = <Switch disabled aria-hidden tabIndex={-1} />
  const button = (label: string) =>
    has.manage && (
      <Button variant="outline" disabled>
        {label}
      </Button>
    )
  if (!has.paid)
    return (
      <div className="rounded-lg bg-surface px-4 py-3">
        <TextSkeleton className="w-80" />
      </div>
    )
  return (
    <div className="flex flex-col gap-10" inert>
      <Section title="Company sign-in" action={button(has.connected ? "Edit" : "Set up")}>
        <Row label="Identity provider">{value}</Row>
        <Row label="Email domains">{value}</Row>
        {has.connected && (
          <Row label={<span className={wraps ? "block w-min" : undefined}>Your team’s link</span>}>{value}</Row>
        )}
        <SettingRow label="Require SSO" description={requireAbout}>
          {toggle}
        </SettingRow>
        {has.oidc && (
          <SettingRow label="Allow private accounts" description={privateAbout}>
            {toggle}
          </SettingRow>
        )}
        <SettingRow label="Join on first sign-in" description={joinAbout}>
          {toggle}
        </SettingRow>
        <Row label="Session length">
          <Skeleton className="h-8 w-40" />
        </Row>
        <div className="flex flex-col gap-2 border-b border-divider py-3 text-sm">
          <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2">
            <ExemptAbout />
            {has.manage && <Skeleton className="h-8 w-48 shrink-0" />}
          </div>
          {Array.from({ length: has.exempt }, (_, row) => (
            <div key={row} className="flex items-center justify-between gap-4 pl-1">
              {value}
              {button("Remove")}
            </div>
          ))}
        </div>
      </Section>
      {has.manage && (
        <Section
          title="Setup link"
          info={setupLinkAbout}
          action={
            <span className="flex gap-2">
              {has.link && button("Cancel link")}
              {button(has.link ? "New link" : "Send a setup link")}
            </span>
          }
        >
          {has.link &&
            ["Made by", "Works until", "Opened"].map((label) => (
              <Row key={label} label={label}>
                {value}
              </Row>
            ))}
        </Section>
      )}
      <Section
        title="Directory sync"
        info={directoryAbout}
        action={button(["Set up", "New token", "New key"][has.directory])}
      >
        {has.directory === 0 && <div className="border-b border-divider py-3">{value}</div>}
        {has.directory === 1 && (
          <>
            <Row label="SCIM address">{value}</Row>
            {Array.from({ length: has.tokens }, (_, row) => (
              <SettingRow
                key={row}
                label={<TextSkeleton className="w-40" />}
                description={<TextSkeleton line="" className="w-48" />}
              >
                {button("Remove")}
              </SettingRow>
            ))}
            <Row label="People">{value}</Row>
            <Row label="Last sync">{value}</Row>
          </>
        )}
        {has.directory === 2 && (
          <>
            <Row label="Service account">{value}</Row>
            <Row label="People at Google">{value}</Row>
            <SettingRow label="Last sync" description={<TextSkeleton line="" className="w-32" />}>
              {button("Sync now")}
            </SettingRow>
          </>
        )}
        {has.directory > 0 && (
          <SettingRow label="Only people in mapped groups" description={mappedAbout}>
            {toggle}
          </SettingRow>
        )}
        {Array.from({ length: has.groups }, (_, row) => (
          <Row key={row} label={value}>
            <Skeleton className="h-8 w-28 sm:w-40" />
          </Row>
        ))}
        {has.others && has.manage && (
          <Row label="Add a group">
            <Skeleton className="h-8 w-60 max-w-full" />
          </Row>
        )}
        {has.directory > 0 && has.manage && (
          <SettingRow label="Turn off directory sync" description="Everyone stays and becomes an ordinary member.">
            {button("Turn off")}
          </SettingRow>
        )}
      </Section>
      {(has.directory > 0 || has.oidc) && <LoadingLog />}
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
  // On a phone the long link takes its label's room, which then wraps.
  const [linkRow] = useKeptHeight("link", connected)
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
        <div ref={linkRow}>
          <Row label="Your team’s link">
            <CopyText value={sso.sign_in_url} className={copyShown} />
          </Row>
        </div>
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

function ExemptAbout({ max }: { max?: number }) {
  return (
    <div className="flex flex-1 basis-60 flex-col gap-0.5">
      <span>Exempt from SSO</span>
      <span className="text-xs text-muted-foreground">
        Up to {max ?? <Skeleton className="inline-block h-2 w-[1ch]" />} members who reach the team without it, for when
        the identity provider is down.
      </span>
    </div>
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
        <ExemptAbout max={identity.sso.exempt_max} />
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
