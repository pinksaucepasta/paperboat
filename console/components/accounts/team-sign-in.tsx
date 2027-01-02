"use client"

import { useMutation } from "@tanstack/react-query"
import { useParams, useSearchParams } from "next/navigation"
import { useEffect, useState } from "react"
import { accountCall } from "@/lib/accounts"
import { ApiError, useApiQuery } from "@/lib/api"
import { teamSignInPath } from "@/lib/api-error"
import { safeReturnPath } from "@/lib/return-path"
import {
  afterCompany,
  entranceQuery,
  setupPage,
  startCompany,
  teamOfEmail,
  testedFromSetup,
  type CompanySignIn,
  type Entrance,
} from "@/lib/team-sign-in"
import { setWorkspace } from "@/lib/workspace"
import { Email } from "@/components/email"
import { AccountFirst } from "@/components/accounts/account-first"
import { AccountCard } from "@/components/accounts/parts"
import { Button } from "@/components/button"
import { ErrorMessage, Failed } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { ProviderReturnCard, useProviderReturn } from "@/components/sign-in-links"
import { Skeleton } from "@/components/ui/skeleton"

/** /login/team: a work address leads to its team's page. */
export function FindTeamSignIn() {
  const after = safeReturnPath(useSearchParams().get("return_to"))
  const [email, setEmail] = useState("")
  const find = useMutation({
    mutationFn: () => teamOfEmail(email),
    onSuccess: ({ team_id }) => window.location.assign(teamSignInPath(team_id, after)),
  })
  const wrong = find.error instanceof ApiError && find.error.code === "company_domain_invalid"
  return (
    <AccountCard title="Company sign-in">
      <form
        className="flex flex-col gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          find.mutate()
        }}
      >
        <TextField
          label="Work email"
          type="email"
          autoComplete="email"
          required
          autoFocus
          value={email}
          onChange={setEmail}
        />
        {wrong ? (
          <p role="alert" className="text-sm text-destructive">
            <ErrorMessage error={find.error} message="Enter your full work email." />
          </p>
        ) : (
          <Failed error={find.error} />
        )}
        <Button type="submit" size="lg" disabled={find.isPending}>
          Continue
        </Button>
        <Button
          size="lg"
          variant="outline"
          nativeButton={false}
          render={<a href={`/auth/sign-in${after ? `?return_to=${encodeURIComponent(after)}` : ""}`} />}
        >
          Sign in another way
        </Button>
      </form>
    </AccountCard>
  )
}

/** /login/team/<team>: one button to the company, after showing which account is open in this browser. */
export function TeamSignIn() {
  const { team } = useParams<{ team: string }>()
  const params = useSearchParams()
  const after = safeReturnPath(params.get("return_to"))
  const invitation = params.get("invitation") ?? undefined
  const entrance = useApiQuery(entranceQuery(team, invitation))
  const done = entrance.data?.next === "signed_in"
  useEffect(() => {
    if (done && after) window.location.replace(after)
  }, [done, after])
  if (entrance.isError) {
    const off = entrance.error instanceof ApiError && entrance.error.code === "company_sign_in_off"
    return (
      <AccountCard title="Company sign-in">
        {off ? (
          <p className="text-sm text-muted-foreground">This team has no company sign-in. Sign in as you always do.</p>
        ) : (
          <Failed error={entrance.error} />
        )}
        {off ? (
          <Button size="lg" onClick={() => window.location.assign("/")}>
            Go to Paperboat
          </Button>
        ) : (
          <Button size="lg" variant="outline" onClick={() => void entrance.refetch()}>
            Retry
          </Button>
        )}
      </AccountCard>
    )
  }
  if (!entrance.data || (done && after))
    return (
      <AccountCard title="Company sign-in">
        <Skeleton className="h-8 w-full" />
        <Skeleton className="h-8 w-full" />
      </AccountCard>
    )
  return <Steps entrance={entrance.data} after={after} invitation={invitation} />
}

function Steps({ entrance, after, invitation }: { entrance: Entrance; after?: string; invitation?: string }) {
  const { name, next, email } = entrance
  const start = useMutation({
    mutationFn: (account: "this" | "work") => startCompany(entrance, account, after, invitation),
  })
  const go = (account: "this" | "work", label: string, second = false) => (
    <Button
      size="lg"
      variant={second ? "outline" : undefined}
      disabled={start.isPending}
      onClick={() => start.mutate(account)}
    >
      <span className="truncate">{label}</span>
    </Button>
  )
  // With the invitation, which another account needs too.
  const invited = invitation ? `${after ? "&" : "?"}invitation=${encodeURIComponent(invitation)}` : ""
  const page = teamSignInPath(entrance.team_id, after) + invited
  if (next === "signed_in")
    return (
      <AccountCard title={`You’re signed in to ${name}`}>
        <Account email={email} page={page} />
        <p className="text-sm text-muted-foreground">You can go back to pb or the app.</p>
        <Button
          size="lg"
          onClick={() => {
            setWorkspace(entrance.team_id)
            window.location.assign("/")
          }}
        >
          <span className="truncate">Open {name}</span>
        </Button>
      </AccountCard>
    )
  if (next === "joining")
    return (
      <AccountCard title={`${name} is adding you`}>
        <Account email={email} page={page} />
        <p className="text-sm text-muted-foreground">This takes a moment. The page goes on by itself.</p>
      </AccountCard>
    )
  return (
    <AccountCard title={next === "choose" ? `Join ${name}` : `Sign in to ${name}`}>
      <Account email={email} page={page} />
      {next === "no_access" && (
        <p className="text-sm text-muted-foreground">
          This account has no access to {name}. Ask one of its admins for an invitation.
        </p>
      )}
      {next === "access_off" && (
        <p className="text-sm text-muted-foreground">
          Your company turned off your access to {name}. If that is a mistake, ask its IT team.
        </p>
      )}
      {next === "work_only" && (
        <>
          <p className="text-sm text-muted-foreground">{name} only allows work accounts.</p>
          {go("work", "Use a work account")}
        </>
      )}
      {next === "choose" && (
        <>
          {go("this", `Join ${name} with this account`)}
          {go("work", "Use a separate work account", true)}
        </>
      )}
      {next === "sign_in" && go(email ? "this" : "work", `Sign in with ${name}`)}
      <Failed error={start.error} />
    </AccountCard>
  )
}

/** The Paperboat account this browser has open, so that a wrong one is seen before the trip. */
function Account({ email, page }: { email?: string; page: string }) {
  if (!email) return null
  return (
    <div className="flex min-h-8 items-center justify-between gap-3 text-sm">
      <Email value={email} revealable className="truncate" />
      <Button
        variant="outline"
        nativeButton={false}
        render={<a href={`/auth/switch?return_to=${encodeURIComponent(page)}`} />}
      >
        Use another
      </Button>
    </div>
  )
}

/** Back from the company. A test of the settings goes back to them; a sign-in to the team's page, which says how it stands. */
export function TeamSignInReturn() {
  const { team } = useParams<{ team: string }>()
  const [setup] = useState(testedFromSetup)
  const entrance = useApiQuery(entranceQuery(team))
  const { error, failed } = useProviderReturn<CompanySignIn>(
    (path, body) => accountCall("POST", path, body),
    (result) =>
      // A full load: the browser may have another account now.
      window.location.replace(
        result.state === "tested"
          ? setup
            ? `${setupPage}&step=done`
            : `/team/sign-in?team=${encodeURIComponent(team)}&step=done`
          : teamSignInPath(team, afterCompany(team)),
      ),
    team,
  )
  if (error instanceof ApiError && error.code === "company_account_first")
    return (
      <AccountFirst
        email={(error.details as { email?: string } | undefined)?.email}
        open={Boolean(entrance.data?.email)}
        returnTo={teamSignInPath(team, afterCompany(team))}
      />
    )
  return (
    <ProviderReturnCard
      Card={AccountCard}
      failed={failed}
      failedTitle="Company sign-in failed"
      error={error}
      retry={setup ? `${setupPage}&step=test` : teamSignInPath(team)}
    />
  )
}
