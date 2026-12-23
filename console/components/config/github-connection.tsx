"use client"

import { GithubLogoIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import { useApiQuery } from "@/lib/api"
import { disconnectGitHub, githubLive, githubStatusQuery, useGitHubConnect } from "@/lib/github"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { Section } from "@/components/section"
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/**
 * Your GitHub account link, which lets you pick your GitHub repositories under Repositories:
 * connect (GitHub returns to /github/callback and back here) or disconnect. It names no repository.
 */
export function GitHubConnection() {
  const queryClient = useQueryClient()
  const status = useApiQuery(githubStatusQuery)
  const [disconnecting, setDisconnecting] = useShellState("config/github-connection.tsx:disconnecting", false)
  const [switching, setSwitching] = useShellState("config/github-connection.tsx:switching", false)
  const connect = useGitHubConnect("/config")
  // Busy from the click until the browser has left for GitHub (success only starts the navigation).
  const leaving = connect.isPending || connect.isSuccess
  if (!githubLive) return null
  if (!status.data) {
    const loading = (
      // The connected row (the usual case), its words as they are and the account as a placeholder.
      <Section
        title="GitHub account"
        action={
          <Button variant="outline" size="lg" tabIndex={-1} aria-hidden className="pointer-events-none">
            Disconnect
          </Button>
        }
      >
        <div className="flex min-h-12 items-center gap-3 border-b border-divider py-2 text-sm">
          <Skeleton className="size-6 shrink-0 rounded-full" />
          <span>
            Connected as <Skeleton className="inline-block h-3 w-20 align-middle" />
          </span>
        </div>
      </Section>
    )
    return status.isError ? (
      <LoadError what="your GitHub account" error={status.error} retry={() => status.refetch()} instead={loading} />
    ) : (
      loading
    )
  }
  const data = status.data
  return (
    <Section
      title="GitHub account"
      action={
        <div className="flex gap-2">
          {data.connected && (
            <Button variant="outline" size="lg" disabled={leaving} onClick={() => setDisconnecting(true)}>
              Disconnect
            </Button>
          )}
          {/* Switching goes through GitHub's account picker; it needs no disconnect (config sync may block that). */}
          {data.connected && !data.reconnect_required && (
            <Button variant="outline" size="lg" disabled={leaving} onClick={() => setSwitching(true)}>
              {leaving && connect.variables === true ? "Opening GitHub…" : "Switch account"}
            </Button>
          )}
          {data.reconnect_required ? (
            <Button size="lg" disabled={leaving} onClick={() => connect.mutate(true)}>
              <GithubLogoIcon data-icon="inline-start" weight="fill" />
              {leaving ? "Opening GitHub…" : "Reconnect GitHub"}
            </Button>
          ) : (
            (!data.connected || data.install_required) && (
              <Button size="lg" disabled={leaving} onClick={() => connect.mutate()}>
                <GithubLogoIcon data-icon="inline-start" weight="fill" />
                {leaving && connect.variables !== true ? "Opening GitHub…" : "Connect GitHub"}
              </Button>
            )
          )}
        </div>
      }
    >
      <div
        className="flex min-h-12 items-center gap-3 border-b border-divider py-2 text-sm"
        data-github={data.connected ? "connected" : "disconnected"}
      >
        {data.connected ? (
          <>
            <Avatar className="size-6">
              {data.avatar_url && <AvatarImage src={data.avatar_url} alt="" />}
              <AvatarFallback>{data.login?.slice(0, 1).toUpperCase()}</AvatarFallback>
            </Avatar>
            <span>
              Connected as <span className="font-medium">{data.login}</span>
            </span>
          </>
        ) : (
          <span className="text-muted-foreground">Connect GitHub to pick your private repositories.</span>
        )}
      </div>
      {data.reconnect_required && (
        <p className="py-2 text-sm text-destructive" data-github-broken>
          GitHub no longer accepts this connection: the account may be suspended, or its access was removed. Reconnect
          with the GitHub account you want to use.
        </p>
      )}
      {data.install_required && (
        <p className="py-2 text-sm text-destructive">
          The Paperboat app isn’t installed on this GitHub account. Connect GitHub to install it.
        </p>
      )}
      {data.missing_scopes.length > 0 && (
        <p className="py-2 text-sm text-destructive">
          GitHub is missing access Paperboat needs; connect again to grant it.
        </p>
      )}
      {connect.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={connect.error} />
        </p>
      )}
      <ConfirmAction
        open={switching}
        onOpenChange={setSwitching}
        title="Switch GitHub account?"
        description={`GitHub asks which account to connect. Machines syncing from repositories only ${data.login ?? "this account"} can reach stop syncing until you set them up from the new account.`}
        action="Continue to GitHub"
        pending="Opening GitHub…"
        mutation={{
          mutationFn: () => connect.mutateAsync(true),
        }}
      />
      <ConfirmAction
        open={disconnecting}
        onOpenChange={setDisconnecting}
        title="Disconnect GitHub?"
        description="Machines using your GitHub repositories stop syncing until you reconnect. The repositories stay. You can also revoke Paperboat in GitHub, under Settings, Applications."
        action="Disconnect"
        pending="Disconnecting…"
        mutation={{
          mutationFn: () => disconnectGitHub(),
          onSuccess: (next) => queryClient.setQueryData(githubStatusQuery.queryKey, next),
        }}
      />
    </Section>
  )
}
