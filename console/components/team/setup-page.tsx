"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { useRouter, useSearchParams } from "next/navigation"
import { useState } from "react"
import { ApiError, useApiQuery } from "@/lib/api"
import {
  finishSetup,
  identityQuery,
  linkedTeam,
  oidcNames,
  openSetupLink,
  type SetupVisit,
  type TeamIdentity,
} from "@/lib/identity"
import { useLinkToken } from "@/lib/link-token"
import { setupPage } from "@/lib/team-sign-in"
import { Button } from "@/components/button"
import { Failed } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import { Section, SettingRow } from "@/components/section"
import { SignInCard, SignInSkeleton } from "@/components/sign-in-card"
import { CompanySteps } from "@/components/team/company-setup"
import { DirectorySetup } from "@/components/team/directory-setup"

/**
 * Where a setup link leads: somebody at the company, who needs no account here, sets up the sign-in and the directory with
 * the steps the console has. The link's token leaves the address at once; a cookie keeps this browser in.
 */
export function SetupPage() {
  const token = useLinkToken()
  const [finished, setFinished] = useState(false)
  const visit = useQuery({
    queryKey: ["setup-link", token],
    queryFn: () => openSetupLink(token ?? ""),
    enabled: token !== undefined,
    staleTime: Infinity,
    retry: false,
  })
  if (finished)
    return (
      <SignInCard title="You’re done">
        <p className="text-sm text-muted-foreground">
          {visit.data?.team}’s admins got a message. This link no longer works, and you can close this page.
        </p>
      </SignInCard>
    )
  if (visit.isError) {
    const ended = visit.error instanceof ApiError && visit.error.code === "setup_link_ended"
    return (
      <SignInCard title={ended ? "This link no longer works" : "Setup didn’t open"}>
        <Failed error={visit.error} />
        {!ended && (
          <Button size="lg" variant="outline" onClick={() => void visit.refetch()}>
            Retry
          </Button>
        )}
      </SignInCard>
    )
  }
  if (!visit.data)
    return (
      <SignInCard wide title="Company setup">
        <SignInSkeleton />
      </SignInCard>
    )
  return <Setup visit={visit.data} onFinished={() => setFinished(true)} />
}

function Setup({ visit, onFinished }: { visit: SetupVisit; onFinished: () => void }) {
  const router = useRouter()
  const steps = useSearchParams().has("step")
  const team = linkedTeam(visit.team_id)
  const identity = useApiQuery(identityQuery(team))
  return (
    <SignInCard wide title={`Set up ${visit.team}`}>
      {identity.isError ? (
        <LoadError what="setup" error={identity.error} retry={() => identity.refetch()} />
      ) : !identity.data ? (
        <SignInSkeleton />
      ) : steps ? (
        <CompanySteps
          team={team}
          identity={identity.data}
          canManageBilling={false}
          page={setupPage}
          leave={() => router.push("/setup")}
        />
      ) : (
        <Overview team={visit.team_id} identity={identity.data} onFinished={onFinished} />
      )}
    </SignInCard>
  )
}

function Overview({ team, identity, onFinished }: { team: string; identity: TeamIdentity; onFinished: () => void }) {
  const router = useRouter()
  const [directorySetup, setDirectorySetup] = useState(false)
  const { sso, directory } = identity
  const finish = useMutation({ mutationFn: () => finishSetup(team), onSuccess: onFinished })
  const google = directory.source === "google"
  const signIn = sso.oidc_untested
    ? "Waits for a test sign-in"
    : sso.oidc
      ? oidcNames[sso.oidc.kind]
      : sso.kind === "saml"
        ? "SAML"
        : "People sign in with their work account."
  return (
    <>
      <Section title="Connect your company">
        <SettingRow label="Company sign-in" description={signIn}>
          {!sso.kind && (
            <Button variant="outline" onClick={() => router.push(`${setupPage}&step=current`)}>
              {sso.oidc_untested ? "Edit" : "Set up"}
            </Button>
          )}
        </SettingRow>
        <SettingRow
          label="Directory sync"
          description={
            directory.enabled
              ? google
                ? "Google Workspace"
                : "Connected over SCIM"
              : "Optional. Your provider adds and removes people."
          }
        >
          {!directory.enabled && (
            <Button variant="outline" onClick={() => setDirectorySetup(true)}>
              Set up
            </Button>
          )}
        </SettingRow>
      </Section>
      <Failed error={finish.error} />
      <div>
        <Button
          size="lg"
          disabled={finish.isPending || (!sso.kind && !directory.enabled)}
          onClick={() => finish.mutate()}
        >
          {finish.isPending ? "Finishing…" : "Finish"}
        </Button>
      </div>
      {directorySetup && (
        <DirectorySetup team={linkedTeam(team)} google={false} close={() => setDirectorySetup(false)} />
      )}
    </>
  )
}
