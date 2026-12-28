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
import { roleLabels, type Team } from "@/lib/teams"
import { useTimeFormat } from "@/lib/use-time-format"
import { NativeSelect } from "@/components/native-select"
import { Row, Section, SettingRow } from "@/components/section"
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
import { Badge } from "@/components/ui/badge"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/switch"
import { ErrorMessage } from "@/components/error-reference"

/**
 * Team → Security: verified domains, single sign-on (require it, session length, sign-up on first
 * sign-in, exemptions) and directory sync (which groups give which role). Setting up the identity
 * provider happens in WorkOS's Admin Portal, opened from here; it returns to this tab.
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
  const needs = (what: string, addon: string) => (
    <p className="rounded-lg bg-surface px-4 py-3 text-sm text-muted-foreground">
      {what} needs the {addon} add-on.{" "}
      {canManageBilling ? (
        <Link href="/billing" className="text-foreground underline underline-offset-4">
          Add it in Billing
        </Link>
      ) : (
        "Ask the owner or a billing admin to add it in Billing."
      )}
    </p>
  )
  return (
    <div className="flex flex-col gap-10">
      {data.sso_addon ? (
        <>
          <Domains team={team} identity={data} />
          <SingleSignOn team={team} identity={data} names={names} />
        </>
      ) : (
        needs("Single sign-on", "SSO")
      )}
      {data.scim_addon ? <Directory team={team} identity={data} /> : needs("Directory sync", "SCIM")}
    </div>
  )
}

function usePortal(team: Team) {
  return useMutation({
    mutationFn: (intent: PortalIntent) => openPortal(team.team_id, intent),
    // The Admin Portal is WorkOS's page; a new tab keeps the console where it was.
    onSuccess: ({ url }) => window.open(url, "_blank", "noopener"),
  })
}

function useSaveIdentity(team: Team) {
  const queryClient = useQueryClient()
  return (next: TeamIdentity) => queryClient.setQueryData(identityQuery(team.team_id).queryKey, next)
}

function PortalButton({ team, intent, children }: { team: Team; intent: PortalIntent; children: React.ReactNode }) {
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

function State({ ok, children }: { ok: boolean; children: React.ReactNode }) {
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

const ready = (state: string) => state === "active" || state === "verified" || state === "linked"
const domainStates: Record<string, string> = {
  verified: "Verified",
  pending: "Waiting for DNS",
  failed: "Couldn’t be verified",
}

function Domains({ team, identity }: { team: Team; identity: TeamIdentity }) {
  const domains = identity.sso.domains
  return (
    <Section
      title="Email domains"
      action={
        identity.can_manage && (
          <PortalButton team={team} intent="domain_verification">
            Verify a domain
          </PortalButton>
        )
      }
    >
      <EmailDomainsAbout />
      {domains.length ? (
        domains.map((domain) => (
          <Row
            key={domain.domain}
            label={
              <WithDot dot={ready(domain.state) && <HoverTip label="Verified" content={<StatusDot online />} />}>
                {domain.domain}
              </WithDot>
            }
          >
            {!ready(domain.state) && <State ok={false}>{domainStates[domain.state] ?? "Not verified"}</State>}
          </Row>
        ))
      ) : (
        <p className="py-3 text-sm text-muted-foreground">No verified domains yet.</p>
      )}
    </Section>
  )
}

function EmailDomainsAbout() {
  return (
    <p className="border-b border-divider py-3 text-sm text-muted-foreground">
      They decide who signs in through your company’s identity provider. They are not addresses for tunnels.
    </p>
  )
}

const hour = 3600
const requireSsoAbout = "Members sign in only through your identity provider, except those you exempt."
const joinAbout = "People from your verified domains become members the first time they sign in with SSO."

/** The sections, their titles and settings as they load, with placeholders for the values. */
function SecuritySkeleton() {
  const value = <Skeleton className="my-0.5 h-4 w-32" />
  const toggle = <Switch disabled aria-hidden tabIndex={-1} />
  return (
    <div className="flex flex-col gap-10">
      <Section title="Email domains">
        <EmailDomainsAbout />
        <div className="flex min-h-11 items-center border-b border-divider py-1">{value}</div>
      </Section>
      <Section title="Single sign-on">
        <Row label="Identity provider">{value}</Row>
        <SettingRow label="Require SSO" description={requireSsoAbout}>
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

function SingleSignOn({ team, identity, names }: { team: Team; identity: TeamIdentity; names: Map<string, string> }) {
  const save = useSaveIdentity(team)
  const sso = identity.sso
  const [review, setReview] = useState<SsoReview>()
  const change = useMutation({
    mutationFn: (next: SsoChange) => updateSso(team.team_id, next),
    onSuccess: (next) => {
      setReview(undefined)
      save(next)
    },
    onError: (error) => {
      // Requiring SSO first lists who would lose access; the same request with the digest confirms.
      if (error instanceof ApiError && error.code === "sso_review_required") setReview(error.details as SsoReview)
    },
  })
  const connected = sso.connections.some((connection) => ready(connection.state))
  const sessions = [...new Set([...sessionChoices, sso.session_seconds])]
    .filter((seconds) => seconds >= sso.session_min_seconds && seconds <= sso.session_max_seconds)
    .sort((a, b) => a - b)
  const failed = change.isError && !(change.error instanceof ApiError && change.error.code === "sso_review_required")

  return (
    <Section
      title="Single sign-on"
      action={
        identity.can_manage && (
          <PortalButton team={team} intent="sso">
            {connected ? "Edit SSO" : "Set up SSO"}
          </PortalButton>
        )
      }
    >
      <Row label="Identity provider">
        {sso.connections.length ? (
          <span className="flex flex-wrap items-center gap-x-3">
            {sso.connections.map((connection, index) => (
              <WithDot
                capitals
                key={index}
                dot={
                  <HoverTip
                    label={connection.state === "active" ? "Active" : "Not active"}
                    content={<StatusDot online={connection.state === "active"} />}
                  />
                }
              >
                {providerName(connection.type)}
              </WithDot>
            ))}
          </span>
        ) : (
          <span className="text-muted-foreground">Not set up</span>
        )}
      </Row>
      <Toggle
        label="Require SSO"
        description={requireSsoAbout}
        checked={sso.required}
        disabled={!identity.can_manage || change.isPending || (!sso.required && !connected)}
        onChange={(required) => change.mutate({ required })}
      />
      <Toggle
        label="Join on first sign-in"
        description={joinAbout}
        checked={sso.jit}
        disabled={!identity.can_manage || change.isPending}
        onChange={(jit) => change.mutate({ jit })}
      />
      <Row label="Session length" htmlFor="sso-session">
        <NativeSelect
          id="sso-session"
          className="w-40 shrink-0"
          value={sso.session_seconds}
          disabled={!identity.can_manage || change.isPending}
          onChange={(event) => change.mutate({ session_seconds: Number(event.target.value) })}
        >
          {sessions.map((seconds) => (
            <option key={seconds} value={seconds}>
              {sessionLabel(seconds)}
            </option>
          ))}
        </NativeSelect>
      </Row>
      {failed && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={change.error} />
        </p>
      )}
      <Exemptions team={team} identity={identity} names={names} />

      <AlertDialog open={Boolean(review)} onOpenChange={(open) => !open && setReview(undefined)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Require SSO?</AlertDialogTitle>
            <AlertDialogDescription>
              {review?.members.length === 1 ? "This member loses" : `These ${review?.members.length} members lose`}{" "}
              access until they sign in with SSO:
            </AlertDialogDescription>
          </AlertDialogHeader>
          <ul className="max-h-48 overflow-y-auto text-sm">
            {review?.members.map((member) => (
              <li key={member.account_id} className="py-0.5">
                {names.get(member.account_id) ?? member.email}
              </li>
            ))}
          </ul>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => review && change.mutate({ required: true, confirm: review.digest })}>
              Require SSO
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </Section>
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
  const save = useSaveIdentity(team)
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
            Up to {identity.sso.exempt_max} members who can still sign in without SSO, for when the identity provider is
            down.
          </span>
        </div>
        {identity.can_manage && exempt.length < identity.sso.exempt_max && others.length > 0 && (
          <NativeSelect
            aria-label="Exempt a member"
            className="w-48 shrink-0"
            value=""
            disabled={change.isPending}
            onChange={(event) => event.target.value && change.mutate({ account: event.target.value, on: true })}
          >
            <option value="">Add a member</option>
            {others.map((member) => (
              <option key={member.account_id} value={member.account_id}>
                {name(member.account_id)}
              </option>
            ))}
          </NativeSelect>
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
  const save = useSaveIdentity(team)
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
          <PortalButton team={team} intent="dsync">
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
                <NativeSelect
                  id={`group-${group.id}`}
                  className="w-40 shrink-0"
                  value={group.role}
                  disabled={!identity.can_manage || change.isPending}
                  onChange={(event) =>
                    change.mutate({
                      roles: { ...current, [group.id]: event.target.value },
                      mappedOnly: directory.mapped_only,
                    })
                  }
                >
                  <option value="">No role</option>
                  {groupRoles.map((role) => (
                    <option key={role} value={role}>
                      {roleLabels[role]}
                    </option>
                  ))}
                </NativeSelect>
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
