"use client"

import { useMutation } from "@tanstack/react-query"
import Link from "next/link"
import { useRouter, useSearchParams } from "next/navigation"
import { useState } from "react"
import { useApiQuery, useWorkspace, workspacesQuery } from "@/lib/api"
import { cleanDomain, domainPattern } from "@/lib/domains"
import {
  addDomain,
  identityQuery,
  oidcNames,
  removeDomain,
  removeOidc,
  saveOidc,
  startOidcTest,
  verifyDomain,
  type OidcKind,
  type SsoDomain,
  type TeamIdentity,
} from "@/lib/identity"
import { providerPage } from "@/lib/provider-page"
import { rememberSetup } from "@/lib/team-sign-in"
import { cn } from "@/lib/utils"
import { Button } from "@/components/button"
import { CommandBlock } from "@/components/command-block"
import { Failed } from "@/components/error-reference"
import { FieldName, TextField } from "@/components/fields"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { DangerRow, DangerZone, Row, Section, SettingRow } from "@/components/section"
import { KeptPart } from "@/components/kept"
import { useCount } from "@/lib/last-count"
import { Field } from "@/components/ui/field"
import {
  domainStates,
  NeedsBilling,
  PortalButton,
  ready,
  State,
  useSaveIdentity,
} from "@/components/team/team-security"

type Choice = OidcKind | "saml"
const choices: { kind: Choice; title: string }[] = [
  { kind: "okta", title: "Okta" },
  { kind: "microsoft", title: "Microsoft Entra ID" },
  { kind: "google", title: "Google Workspace" },
  { kind: "other", title: "Another provider (OpenID Connect)" },
  { kind: "saml", title: "SAML (paid add-on)" },
]

const steps = ["provider", "domain", "settings", "test"] as const
type Step = (typeof steps)[number] | "saml" | "done"
const titles: Record<(typeof steps)[number], string> = {
  provider: "Provider",
  domain: "Email domain",
  settings: "Settings",
  test: "Test sign-in",
}

/**
 * The team's company sign-in, step by step: the provider, a domain that DNS proves, the values both sides need, and a
 * test sign-in. SAML is set up on our provider's own pages instead. The step and the provider are in the address, so the
 * way back from the company's page and a reload land where they were.
 */
export function CompanySetup() {
  const params = useSearchParams()
  const workspace = useWorkspace()
  const workspaces = useApiQuery(workspacesQuery).data
  const team = params.get("team") ?? (workspace?.kind === "team" ? workspace.id : "")
  const role = workspaces?.find((item) => item.id === team)?.role ?? ""
  const identity = useApiQuery({ ...identityQuery(team), enabled: Boolean(team) })
  if (identity.isError)
    return <LoadError what="company sign-in" error={identity.error} retry={() => identity.refetch()} />
  if (!identity.data) return <LoadingSetup />
  const data = identity.data
  const canManageBilling = role === "owner" || role === "billing"
  if (!data.paid)
    return <NeedsBilling canManageBilling={canManageBilling}>Company sign-in needs a paid plan.</NeedsBilling>
  if (!data.can_manage)
    return <p className="py-3 text-sm text-muted-foreground">Only the owner and admins set up company sign-in.</p>
  return (
    <CompanySteps team={team} identity={data} canManageBilling={canManageBilling} page={`/team/sign-in?team=${team}`} />
  )
}

/** The steps, in the console or on the page of a setup link, where `leave` goes back to its overview. */
export function CompanySteps({
  team,
  identity: data,
  canManageBilling,
  page,
  leave,
}: {
  team: string
  identity: TeamIdentity
  canManageBilling: boolean
  /** The address the steps are part of, with its first parameter. */
  page: string
  leave?: () => void
}) {
  const router = useRouter()
  const params = useSearchParams()
  const { sso } = data
  const saved = sso.oidc_untested ?? sso.oidc
  const asked = params.get("provider") as Choice | null
  const kind: Choice | undefined =
    choices.find((choice) => choice.kind === asked)?.kind ?? (sso.kind === "saml" ? "saml" : saved?.kind)
  const proved = sso.domains.some((domain) => domain.source === "dns" && ready(domain.state))
  const go = (step: Step, provider = kind) =>
    router.push(`${page}&${new URLSearchParams({ step, ...(provider && { provider }) })}`)
  // The first step that is still open, unless the address names one that can be shown.
  const open: Step = !kind
    ? "provider"
    : kind === "saml"
      ? "saml"
      : !proved
        ? "domain"
        : saved?.kind !== kind
          ? "settings"
          : sso.oidc_untested
            ? "test"
            : "done"
  const order: Step[] = ["provider", "domain", "settings", "test", "done"]
  const wanted = params.get("step") as Step | null
  const step = wanted && order.includes(wanted) && order.indexOf(wanted) <= order.indexOf(open) ? wanted : open
  const shared = { team, identity: data, go, leave }

  return (
    <Shown step={step}>
      {step === "provider" && <ProviderStep {...shared} chosen={kind} />}
      {step === "saml" && <SamlStep {...shared} canManageBilling={canManageBilling} />}
      {step === "domain" && <DomainStep {...shared} />}
      {step === "settings" && kind && kind !== "saml" && <SettingsStep key={kind} {...shared} kind={kind} />}
      {step === "test" && <TestStep {...shared} />}
      {step === "done" && <Done {...shared} />}
    </Shown>
  )
}

/** The steps and the open one; until that is known (without `step`), as the page was the last time. */
function Shown({ step, children }: { step?: Step; children?: React.ReactNode }) {
  // Behind the numbered steps: those that stand alone.
  const at = useCount("step", step && (isNumbered(step) ? steps.indexOf(step) : steps.length))
  return (
    <div className="flex flex-col gap-8">
      {at < steps.length && <Progress step={steps[at]} />}
      <KeptPart name="step" first={240} className="gap-8">
        {children}
      </KeptPart>
    </div>
  )
}

const isNumbered = (step: Step): step is (typeof steps)[number] => (steps as readonly Step[]).includes(step)

export const LoadingSetup = () => <Shown />

type Shared = { team: string; identity: TeamIdentity; go: (step: Step, provider?: Choice) => void; leave?: () => void }

function Progress({ step }: { step: (typeof steps)[number] }) {
  const at = steps.indexOf(step)
  return (
    <ol className="flex flex-wrap gap-x-6 gap-y-1 text-sm">
      {steps.map((entry, index) => (
        <li
          key={entry}
          aria-current={index === at ? "step" : undefined}
          className={cn(index === at ? "font-medium" : "text-muted-foreground")}
        >
          {index + 1}. {titles[entry]}
        </li>
      ))}
    </ol>
  )
}

function Actions({ back, children }: { back?: () => void; children?: React.ReactNode }) {
  return (
    <div className="flex gap-2">
      {back && (
        <Button variant="outline" size="lg" type="button" onClick={back}>
          Back
        </Button>
      )}
      {children}
    </div>
  )
}

function ProviderStep({ identity, go, leave, chosen }: Shared & { chosen?: Choice }) {
  const { kind } = identity.sso
  return (
    <>
      <Section title="Where do your people sign in?">
        {choices.map((choice) => (
          <SettingRow key={choice.kind} label={choice.title}>
            <Button
              variant="outline"
              aria-label={`Choose ${choice.title}`}
              // One kind at a time: the other is removed first.
              disabled={kind !== "" && (kind === "saml") !== (choice.kind === "saml")}
              onClick={() => go(choice.kind === "saml" ? "saml" : "domain", choice.kind)}
            >
              {chosen === choice.kind ? "Continue" : "Choose"}
            </Button>
          </SettingRow>
        ))}
      </Section>
      {leave && <Actions back={leave} />}
    </>
  )
}

function SamlStep({ team, identity, go, leave, canManageBilling }: Shared & { canManageBilling: boolean }) {
  const { sso } = identity
  const back = sso.kind === "saml" ? undefined : () => go("provider", "saml")
  if (!identity.saml_addon)
    return (
      <>
        <NeedsBilling canManageBilling={canManageBilling}>SAML needs the SAML add-on.</NeedsBilling>
        <Actions back={back} />
      </>
    )
  return (
    <>
      <Section title="SAML">
        <SettingRow stack label="1. Verify your email domain" description="A guide shows the DNS record to add.">
          <PortalButton team={team} intent="domain_verification">
            Verify a domain
          </PortalButton>
        </SettingRow>
        {sso.domains.map((domain) => (
          <Row key={domain.domain} label={domain.domain}>
            <State ok={ready(domain.state)}>{domainStates[domain.state] ?? "Not verified"}</State>
          </Row>
        ))}
        <SettingRow
          stack
          label="2. Connect your provider"
          description="A guide for each provider, with a test at the end."
        >
          <PortalButton team={team} intent="sso">
            {sso.connections.length ? "Edit connection" : "Connect"}
          </PortalButton>
        </SettingRow>
        <Row label="Connection">
          {sso.kind === "saml" ? (
            <State ok>Connected</State>
          ) : (
            <span className="text-muted-foreground">Not connected</span>
          )}
        </Row>
      </Section>
      <Actions back={back}>
        <ToSecurity team={team} leave={leave} />
      </Actions>
    </>
  )
}

const ToSecurity = ({ team, leave }: { team: string; leave?: () => void }) =>
  leave ? (
    <Button size="lg" onClick={leave}>
      Done
    </Button>
  ) : (
    <Button
      size="lg"
      nativeButton={false}
      render={<Link href={`/team?team=${encodeURIComponent(team)}&tab=security`} />}
    >
      Done
    </Button>
  )

function DomainStep({ team, identity, go, leave }: Shared) {
  const save = useSaveIdentity(team)
  const [domain, setDomain] = useState("")
  const [tried, setTried] = useState(false)
  const domains = identity.sso.domains.filter((entry) => entry.source === "dns")
  const typed = cleanDomain(domain)
  const wrong = tried && !domainPattern.test(typed)
  const add = useMutation({
    mutationFn: () => addDomain(team, typed),
    onSuccess: (next) => {
      save(next)
      setDomain("")
      setTried(false)
    },
  })
  return (
    <>
      <Section title="Your company’s email domain">
        {domains.map((entry) => (
          <Domain key={entry.domain} team={team} domain={entry} fixed={Boolean(leave)} />
        ))}
        <form
          className="flex flex-col gap-2 py-3"
          noValidate
          onSubmit={(event) => {
            event.preventDefault()
            setTried(true)
            if (domainPattern.test(typed)) add.mutate()
          }}
        >
          <div className="flex items-end gap-2 sm:max-w-md">
            <TextField
              label={domains.length ? "Another domain" : "Domain"}
              lowercase
              placeholder="company.com"
              autoComplete="off"
              spellCheck={false}
              value={domain}
              onChange={setDomain}
              aria-invalid={wrong}
            />
            <Button variant="outline" type="submit" disabled={add.isPending}>
              {add.isPending ? "Adding…" : "Add domain"}
            </Button>
          </div>
          {wrong && <p className="text-xs text-destructive">Enter your company’s domain, such as company.com.</p>}
          <Failed error={add.error} />
        </form>
      </Section>
      <Actions back={() => go("provider")}>
        <Button size="lg" disabled={!domains.some((entry) => ready(entry.state))} onClick={() => go("settings")}>
          Continue
        </Button>
      </Actions>
    </>
  )
}

function Domain({ team, domain, fixed }: { team: string; domain: SsoDomain; fixed: boolean }) {
  const save = useSaveIdentity(team)
  const [removing, setRemoving] = useState(false)
  const verify = useMutation({ mutationFn: () => verifyDomain(team, domain.domain), onSuccess: save })
  const done = ready(domain.state)
  return (
    <div className="flex flex-col gap-3 border-b border-divider py-3 text-sm" data-company-domain={domain.domain}>
      <div className="flex min-h-8 items-center justify-between gap-3">
        <span className="min-w-0 truncate font-medium">{domain.domain}</span>
        <span className="flex shrink-0 items-center gap-2">
          <State ok={done}>{domainStates[domain.state] ?? "Not verified"}</State>
          {!fixed && (
            <Button variant="outline" onClick={() => setRemoving(true)} aria-label={`Remove ${domain.domain}`}>
              Remove
            </Button>
          )}
        </span>
      </div>
      {!done && (
        <>
          <p className="text-muted-foreground">Add this TXT record where your domain’s DNS is, then check it.</p>
          <Values
            values={[
              ["Name", domain.record_name ?? ""],
              ["Value", domain.record_value ?? ""],
            ]}
          />
          <div>
            <Button variant="outline" disabled={verify.isPending} onClick={() => verify.mutate()}>
              {verify.isPending ? "Checking…" : "Check record"}
            </Button>
          </div>
          <Failed error={verify.error} />
        </>
      )}
      <ConfirmAction
        open={removing}
        onOpenChange={setRemoving}
        title={`Remove ${domain.domain}?`}
        description="People with an address there can no longer sign in at your company."
        action="Remove"
        pending="Removing…"
        mutation={{ mutationFn: () => removeDomain(team, domain.domain), onSuccess: save }}
      />
    </div>
  )
}

/** Exact values to copy, each whole on its line. */
function Values({ values }: { values: [label: string, value: string][] }) {
  return (
    <dl className="grid grid-cols-[4rem_minmax(0,1fr)] items-center gap-x-3 gap-y-1.5 text-sm">
      {values.map(([label, value]) => (
        <div key={label} className="contents">
          <dt className="text-muted-foreground">{label}</dt>
          <dd className="min-w-0">
            <CommandBlock command={value} label={`Copy ${label.toLowerCase()}`} />
          </dd>
        </div>
      ))}
    </dl>
  )
}

type Guide = {
  /** What to do at the provider; `callback` marks the step that takes our address. */
  steps: (string | "callback")[]
  address?: { label: string; placeholder: string; hint?: string }
  clientId?: string
}

/** What each provider calls things, from their own admin pages. */
const guides: Record<OidcKind, Guide> = {
  okta: {
    steps: [
      "In the Okta admin console open Applications and choose Create App Integration.",
      "Choose OIDC, then Web Application.",
      "Paste this as the sign-in redirect URI:",
      "callback",
      "Assign the people or groups who use Paperboat, and save.",
    ],
    address: { label: "Okta domain", placeholder: "company.okta.com" },
  },
  microsoft: {
    steps: [
      "In the Microsoft Entra admin center open App registrations and choose New registration.",
      "Keep accounts in this organizational directory only.",
      "Under Redirect URI choose Web and paste this:",
      "callback",
      "Under Token configuration add the optional ID token claim email.",
      "Under Certificates & secrets add a client secret and copy its value.",
    ],
    address: {
      label: "Directory (tenant) ID",
      placeholder: "00000000-0000-0000-0000-000000000000",
      hint: "On the app’s Overview page.",
    },
    clientId: "Application (client) ID",
  },
  google: {
    steps: [
      "In the Google Cloud console open Google Auth Platform and set the audience to Internal.",
      "Under Clients create a client of the type Web application.",
      "Paste this under Authorized redirect URIs:",
      "callback",
    ],
  },
  other: {
    steps: [
      "Create an OpenID Connect web application at your provider.",
      "Paste this as its redirect or callback address:",
      "callback",
      "Let it send the scopes openid, email and profile, with email_verified.",
    ],
    address: { label: "Issuer", placeholder: "https://sso.company.com" },
  },
}

/** The address as it was entered: Okta's domain, Microsoft's tenant, or the issuer itself. */
function addressOf({ kind, issuer }: { kind: OidcKind; issuer: string }) {
  if (kind === "google") return ""
  if (kind === "okta") return issuer.replace(/^https:\/\//, "")
  return kind === "microsoft" ? (issuer.match(/([0-9a-f-]{36})\/v2\.0$/)?.[1] ?? "") : issuer
}

function SettingsStep({ team, identity, go, kind }: Shared & { kind: OidcKind }) {
  const save = useSaveIdentity(team)
  const { sso } = identity
  const last = sso.oidc_untested ?? sso.oidc
  const before = last?.kind === kind ? last : undefined
  const guide = guides[kind]
  const was = before && addressOf(before)
  const [address, setAddress] = useState(was ?? "")
  const [clientId, setClientId] = useState(before?.client_id ?? "")
  const [secret, setSecret] = useState("")
  // The saved secret belongs to these two; any other pair needs its own.
  const kept = Boolean(before) && address.trim() === was && clientId.trim() === before?.client_id
  const complete = (!guide.address || address.trim()) && clientId.trim() && (secret || kept)
  const store = useMutation({
    mutationFn: () =>
      saveOidc(team, {
        kind,
        ...(guide.address && { address: address.trim() }),
        client_id: clientId.trim(),
        ...(secret && { client_secret: secret.trim() }),
      }),
    onSuccess: (next) => {
      save(next)
      go("test", kind)
    },
  })
  return (
    <form
      className="flex flex-col gap-8"
      onSubmit={(event) => {
        event.preventDefault()
        if (complete) store.mutate()
      }}
    >
      <Section title={`At ${kind === "other" ? "your provider" : oidcNames[kind]}`}>
        <ol className="flex flex-col gap-3 py-3 text-sm">
          {guide.steps.map((step, index) =>
            step === "callback" ? (
              <li key={step} className="flex list-none flex-col gap-3">
                <CommandBlock command={sso.callback_url} label="Copy callback address" />
                {/* Entra and Google never send a logout token. */}
                {(kind === "okta" || kind === "other") && (
                  <Field className="gap-1.5">
                    <FieldName>Sign-out address</FieldName>
                    <CommandBlock command={sso.sign_out_url} label="Copy sign-out address" />
                  </Field>
                )}
              </li>
            ) : (
              <li key={step} className="flex gap-2">
                <span className="text-muted-foreground tabular-nums">
                  {guide.steps.slice(0, index + 1).filter((entry) => entry !== "callback").length}.
                </span>
                {step}
              </li>
            ),
          )}
        </ol>
      </Section>
      <Section title="Copy these back">
        <div className="flex flex-col gap-4 py-3 sm:max-w-md">
          {guide.address && (
            <TextField
              label={guide.address.label}
              placeholder={guide.address.placeholder}
              hint={guide.address.hint}
              autoComplete="off"
              spellCheck={false}
              value={address}
              onChange={setAddress}
            />
          )}
          <TextField
            label={guide.clientId ?? "Client ID"}
            autoComplete="off"
            spellCheck={false}
            value={clientId}
            onChange={setClientId}
          />
          <TextField
            label="Client secret"
            type="password"
            autoComplete="new-password"
            optional={kept}
            hint={kept ? "Leave empty to keep the saved one." : undefined}
            value={secret}
            onChange={setSecret}
          />
          <Failed error={store.error} />
        </div>
      </Section>
      <Actions back={() => go("domain")}>
        <Button size="lg" type="submit" disabled={!complete || store.isPending}>
          {store.isPending ? "Saving…" : "Save and continue"}
        </Button>
      </Actions>
    </form>
  )
}

function TestStep({ team, identity, go, leave }: Shared) {
  const { sso } = identity
  const test = useMutation({
    mutationFn: async () => {
      const { url } = await startOidcTest(team)
      rememberSetup(Boolean(leave))
      window.location.assign(providerPage(url))
    },
  })
  return (
    <>
      <Section title="Test sign-in">
        <div className="flex flex-col gap-2 py-3 text-sm">
          <p>Sign in once with your own work account. Nothing changes for your team until it works.</p>
          {sso.oidc && (
            <p className="text-muted-foreground">
              Until then members use the settings from before. With another provider, everybody connects their account
              once more.
            </p>
          )}
          <Failed error={test.error} />
        </div>
      </Section>
      <Actions back={() => go("settings")}>
        <Button size="lg" disabled={test.isPending} onClick={() => test.mutate()}>
          {test.isPending ? "Opening…" : "Test sign-in"}
        </Button>
      </Actions>
    </>
  )
}

/** It works: the link for the team, and what can still be changed. */
function Done({ team, identity, go, leave }: Shared) {
  const save = useSaveIdentity(team)
  const [removing, setRemoving] = useState(false)
  const { sso } = identity
  const { tested } = identity.directory
  return (
    <>
      <Section title="Company sign-in">
        <Row label="Identity provider">
          <State ok>{sso.oidc && oidcNames[sso.oidc.kind]}</State>
        </Row>
        <Row label="Email domains">
          {sso.domains
            .filter((domain) => ready(domain.state))
            .map((domain) => domain.domain)
            .join(", ")}
        </Row>
        {tested && (
          <Row label="Groups in the test">
            {tested.sent ? (
              <span title={tested.names.join(", ")}>{tested.names.join(", ") || "None"}</span>
            ) : (
              <span className="text-muted-foreground">Not sent</span>
            )}
          </Row>
        )}
        <div className="flex flex-col gap-2 py-3 text-sm">
          <p>Your team’s link. Everybody signs in there with their work account.</p>
          <CommandBlock command={sso.sign_in_url} label="Copy your team’s link" />
        </div>
      </Section>
      <div className="flex flex-wrap gap-2">
        {/* What works is changed by the owner and the admins, not with a setup link. */}
        {!leave && (
          <>
            <Button variant="outline" size="lg" onClick={() => go("domain")}>
              Edit domains
            </Button>
            <Button variant="outline" size="lg" onClick={() => go("settings")}>
              Edit settings
            </Button>
          </>
        )}
        <ToSecurity team={team} leave={leave} />
      </div>
      {!leave && (
        <DangerZone>
          <DangerRow
            title="Remove company sign-in"
            description={
              sso.required ? "Turn Require SSO off first." : "Members sign in with their Paperboat account again."
            }
            action="Remove"
            disabled={sso.required}
            onAction={() => setRemoving(true)}
          />
        </DangerZone>
      )}
      <ConfirmAction
        open={removing}
        onOpenChange={setRemoving}
        title="Remove company sign-in?"
        description="Your team’s link stops working. Members keep their accounts."
        action="Remove"
        pending="Removing…"
        mutation={{
          mutationFn: () => removeOidc(team),
          onSuccess: (next) => {
            save(next)
            go("provider")
          },
        }}
      />
    </>
  )
}
