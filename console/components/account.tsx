"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useRouter } from "next/navigation"
import { useState } from "react"
import { api, meQuery, useApiQuery, type Me } from "@/lib/api"
import { accountDeletionLive } from "@/lib/account-deletion"
import { setVaultLockAfter, useVaultLockAfter } from "@/lib/envvault/crypto"
import { setAnalyticsOff, useAnalyticsOff } from "@/lib/privacy"
import { setPreferences } from "@/lib/transfer-mode"
import { PasskeysSection, SignInMethodsSection, SignInSessionsSection } from "@/components/accounts/account-sign-in"
import { PersonalStorage } from "@/components/team/team-storage"
import { CliSessions } from "@/components/cli-sessions"
import { useFeature } from "@/lib/features"
import { Email } from "@/components/email"
import { ErrorMessage } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import { TransferModeSection } from "@/components/transfer-mode"
import { TerminalThemeSection } from "@/components/terminal/terminal-theme-setting"
import { DangerRow, DangerZone, Section, SettingRow } from "@/components/section"
import { Button } from "@/components/button"
import { Input } from "@/components/input"
import { SimpleSelect } from "@/components/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/switch"

export function Account() {
  const router = useRouter()
  const profile = useApiQuery(meQuery)
  const me = profile.data
  const queryClient = useQueryClient()
  const hideEmail = useMutation({
    mutationFn: (on: boolean) => setPreferences({ hide_email: on }),
    onSuccess: ({ hide_email }) =>
      queryClient.setQueryData(meQuery.queryKey, (before) => before && { ...before, hide_email }),
  })
  const analyticsOff = useAnalyticsOff()
  const lockAfter = useVaultLockAfter()
  const ownAccounts = useFeature("own_accounts")
  const ownBucket = useFeature("personal_bucket")
  return (
    <>
      <Section title="Profile">
        {!me && profile.isError ? (
          <LoadError
            what="your profile"
            error={profile.error}
            retry={() => profile.refetch()}
            instead={
              <>
                <SettingRow label="Name">
                  <Skeleton className="h-8 w-[17rem]" />
                </SettingRow>
                <SettingRow label="Email">
                  <Skeleton className="h-4 w-48" />
                </SettingRow>
              </>
            }
          />
        ) : (
          <>
            {me ? (
              <ProfileName me={me} />
            ) : (
              <SettingRow label="Name">
                <Skeleton className="h-8 w-[17rem]" />
              </SettingRow>
            )}
            <SettingRow label="Email">
              {me ? <Email value={me.email} revealable /> : <Skeleton className="h-4 w-48" />}
            </SettingRow>
          </>
        )}
      </Section>
      <Section title="Privacy">
        <SettingRow
          label="Hide my email"
          htmlFor="hide-email"
          description="Blurs your email in every browser and in the phone app, for screen sharing and screenshots."
        >
          <Switch
            id="hide-email"
            checked={(hideEmail.isPending ? hideEmail.variables : me?.hide_email) ?? false}
            disabled={!me || hideEmail.isPending}
            onCheckedChange={(on) => hideEmail.mutate(on)}
          />
        </SettingRow>
        {hideEmail.isError && (
          <p className="py-2 text-sm text-destructive">
            <ErrorMessage error={hideEmail.error} />
          </p>
        )}
        <SettingRow
          label="Lock automatically"
          htmlFor="lock-after"
          description="Asks for your environment password again before showing variables and recordings in this browser."
        >
          <SimpleSelect
            id="lock-after"
            name="lock_after"
            className="w-48"
            value={String(lockAfter)}
            onValueChange={(next) => setVaultLockAfter(Number(next))}
            options={[
              { value: "0", label: "Never" },
              { value: "15", label: "After 15 minutes unused" },
              { value: "60", label: "After 1 hour unused" },
              { value: "480", label: "After 8 hours unused" },
            ]}
          />
        </SettingRow>
        <SettingRow
          label="Share usage statistics"
          htmlFor="usage-statistics"
          description="Counts steps like adding a machine or starting a tunnel, tied to a random account id. Never names, emails, commands or content. This browser only."
        >
          <Switch id="usage-statistics" checked={!analyticsOff} onCheckedChange={(on) => setAnalyticsOff(!on)} />
        </SettingRow>
      </Section>
      {ownAccounts && <SignInMethodsSection />}
      {ownAccounts && <PasskeysSection />}
      {ownBucket && <PersonalStorage />}
      <TerminalThemeSection />
      {/* Over relays that are all the owner's own, transfers are always Unlimited. */}
      {!ownAccounts && <TransferModeSection />}
      {ownAccounts ? <SignInSessionsSection /> : <CliSessions />}
      {accountDeletionLive && (
        <DangerZone>
          <DangerRow
            title="Delete account"
            description="The next page lists exactly what’s removed."
            action="Delete account"
            onAction={() => router.push("/account/delete")}
          />
        </DangerZone>
      )}
    </>
  )
}

/** The account's name, edited in place like the team name (PATCH /v1/me/preferences). */
function ProfileName({ me }: { me: Me }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState(me.display_name)
  const save = useMutation({
    mutationFn: () =>
      api("me/preferences", {
        method: "PATCH",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ display_name: name.trim() }),
      }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: meQuery.queryKey }),
  })
  const changed = name.trim() !== me.display_name
  return (
    <>
      <SettingRow label="Name" htmlFor="profile-name">
        <form
          className="flex items-center gap-2"
          onSubmit={(event) => {
            event.preventDefault()
            if (changed && name.trim()) save.mutate()
          }}
        >
          <Input
            id="profile-name"
            className="w-56"
            value={name}
            maxLength={64}
            placeholder="Your name"
            autoComplete="name"
            onChange={(event) => setName(event.target.value)}
          />
          <Button type="submit" disabled={!changed || !name.trim() || save.isPending}>
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        </form>
      </SettingRow>
      {save.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={save.error} />
        </p>
      )}
    </>
  )
}
