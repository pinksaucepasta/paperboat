"use client"

import { useLastCount } from "@/lib/last-count"
import { KeptPart } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"
import { StatusDot, WithDot } from "@/components/status-dot"
import { HoverTip } from "@/components/hover-tip"
import { GithubLogoIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { useApiQuery } from "@/lib/api"
import { useWorkspaceId } from "@/lib/workspace"
import { disconnectGitHub, githubLive, githubStatusQuery, type GitHubAccount } from "@/lib/github"
import { SignInChanged, useConnectGitHub } from "@/components/github/github-token"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { Section } from "@/components/section"
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"
import { ErrorMessage } from "@/components/error-reference"

/** What an account needs from the person, if anything. */
function accountState(account: GitHubAccount) {
  if (account.sign_in_changed) return { broken: true, label: "Not connected", fix: "Connect GitHub" }
  if (account.install_required) return { broken: true, label: "App not installed", fix: "Install app" }
  if (account.reconnect_required) return { broken: true, label: "Access ended", fix: "Reconnect" }
  if (account.missing_scopes.length > 0) return { broken: true, label: "Access missing", fix: "Reconnect" }
  return { broken: false, label: "Connected", fix: "" }
}

const row = "flex min-h-12 items-center gap-3 border-b border-divider py-2 text-sm"

const ownAccount = (
  <p className="border-b border-divider py-2 text-sm text-muted-foreground">
    In a team, your own account only picks which repositories you connect. The team keeps them if you leave.
  </p>
)

/**
 * The GitHub accounts you connected: your private repositories on any of them can be picked under Repositories. Each
 * stands alone, so one that GitHub refuses is repaired or removed without the others noticing.
 */
export function GitHubConnection() {
  const queryClient = useQueryClient()
  const team = useWorkspaceId() !== "personal"
  const status = useApiQuery(githubStatusQuery)
  const [disconnecting, setDisconnecting] = useState<GitHubAccount | null>(null)
  const connect = useConnectGitHub("/config")
  const { leaving } = connect
  const last = useLastCount("github-accounts", status.data?.accounts.length)
  if (!githubLive) return null
  if (!status.data) {
    const loading = (
      <Section
        title="GitHub accounts"
        action={
          <Button variant="outline" size="lg" tabIndex={-1} aria-hidden className="pointer-events-none">
            <GithubLogoIcon data-icon="inline-start" weight="fill" />
            Connect account
          </Button>
        }
      >
        {team && ownAccount}
        <KeptPart name="github-changed" />
        {last === 0 ? (
          <div className={row}>
            <TextSkeleton className="w-64" />
          </div>
        ) : (
          Array.from({ length: last ?? 1 }, (_, index) => (
            <div key={index} className={row}>
              <Skeleton className="size-6 shrink-0 rounded-full" />
              <TextSkeleton className="w-28" />
              <Skeleton className="ml-auto h-8 w-20" />
            </div>
          ))
        )}
      </Section>
    )
    return status.isError ? (
      <LoadError what="your GitHub accounts" error={status.error} retry={() => status.refetch()} instead={loading} />
    ) : (
      loading
    )
  }
  const { accounts, token_url: byToken } = status.data
  return (
    <Section
      title="GitHub accounts"
      action={
        <Button variant="outline" size="lg" disabled={leaving} onClick={() => connect.start()}>
          <GithubLogoIcon data-icon="inline-start" weight="fill" />
          {leaving && !connect.account ? "Opening GitHub…" : "Connect account"}
        </Button>
      }
    >
      {team && ownAccount}
      <KeptPart name="github-changed">
        {accounts.some((account) => account.sign_in_changed) && (
          <SignInChanged byToken={Boolean(byToken)}>
            Connect your account again to go on syncing. Your repositories and the files on your machines stay.
          </SignInChanged>
        )}
      </KeptPart>
      {accounts.length === 0 && (
        <p className={`${row} text-muted-foreground`} data-github="disconnected">
          Connect GitHub to pick your private repositories.
        </p>
      )}
      {accounts.map((account) => {
        const state = accountState(account)
        return (
          <div key={account.id} className={row} data-github={state.broken ? "broken" : "connected"}>
            <Avatar className="size-6">
              {account.avatar_url && <AvatarImage src={account.avatar_url} alt="" />}
              <AvatarFallback>{account.login.slice(0, 1).toUpperCase()}</AvatarFallback>
            </Avatar>
            <div className="flex min-w-0 flex-1 items-center gap-4">
              <WithDot
                capitals
                dot={<HoverTip label={state.label} content={<StatusDot online={!state.broken} bad={state.broken} />} />}
                className="flex-1"
              >
                <span className="truncate font-medium" title={account.login}>
                  {account.login}
                </span>
              </WithDot>
              {state.broken && <span className="truncate text-destructive max-sm:hidden">{state.label}</span>}
            </div>
            {state.broken && (
              <Button disabled={leaving} onClick={() => connect.start(account.id)}>
                {leaving && connect.account === account.id ? "Opening GitHub…" : state.fix}
              </Button>
            )}
            <Button
              variant="outline"
              disabled={leaving}
              aria-label={`Disconnect ${account.login}`}
              onClick={() => setDisconnecting(account)}
            >
              Disconnect
            </Button>
          </div>
        )
      })}
      {connect.error && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={connect.error} />
        </p>
      )}
      {connect.dialog}
      {disconnecting && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setDisconnecting(null)}
          title={`Disconnect ${disconnecting.login}?`}
          description={`Its repositories can no longer be used for config sync. They stay on GitHub, and your other GitHub accounts are not affected. ${
            byToken
              ? "Machines may still have the token, so delete it in this account’s GitHub settings too."
              : "You can also revoke Paperboat in this account’s GitHub settings, under Applications."
          }`}
          action="Disconnect"
          pending="Disconnecting…"
          mutation={{
            mutationFn: () => disconnectGitHub(disconnecting.id),
            onSuccess: (next) => {
              queryClient.setQueryData(githubStatusQuery.queryKey, next)
              void queryClient.invalidateQueries({ queryKey: ["config-sync"] })
            },
          }}
        />
      )}
    </Section>
  )
}
