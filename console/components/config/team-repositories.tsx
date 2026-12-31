"use client"

import { useCount } from "@/lib/last-count"
import { DotsThreeVerticalIcon, KeyIcon, PlusIcon, TrashIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState, type ReactNode } from "react"
import { meQuery, useApiQuery } from "@/lib/api"
import {
  connectTeamAddress,
  connectTeamRepository,
  connectTeamToken,
  machinesStop,
  removeTeamRepository,
  teamReconnectPath,
  teamRepositoriesQuery,
  type TeamRepository,
} from "@/lib/config-sync"
import { githubStatusQuery, useGitHubConnect } from "@/lib/github"
import { allowRuleHref } from "@/lib/policy-rule"
import { ConnectGitHubPrompt, GitHubPicker, GitUrlForm, SourceToggle } from "@/components/config/repositories"
import { GitHubTokensLink, SignInChanged, TokenDialog } from "@/components/github/github-token"
import { ErrorMessage } from "@/components/error-reference"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogTitle } from "@/components/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/dropdown-menu"
import { KeptPart } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"

/** The repositories a team's policy can give its machines (owners and admins). */
export function TeamRepositories({ team }: { team: string }) {
  const queryClient = useQueryClient()
  const query = useApiQuery(teamRepositoriesQuery(team))
  // Without a GitHub app the team gives an access token, for a new repository or again for a connected one.
  const status = useApiQuery(githubStatusQuery)
  const github = status.data
  // How a repository stands, and the notice above them, take both.
  const loading = query.isPending || status.isPending
  const tokenUrl = github?.team_token_url
  // Connected before the server got its GitHub app, or lost it.
  const changed = (repository: TeamRepository) =>
    Boolean(github) &&
    repository.provider === "github" &&
    (repository.state === "sign_in_changed" || repository.access_token !== Boolean(tokenUrl))
  // With the app one of your own accounts shows that the repository is yours to give, so that one comes first.
  const usable = github?.accounts.some((account) => !account.reconnect_required && !account.install_required)
  const [connecting, setConnecting] = useState<true | TeamRepository>()
  const again = connecting === true ? undefined : connecting
  const [source, setSource] = useState<"github" | "git">("github")
  const toggle = <SourceToggle source={source} onChange={setSource} />
  const items = query.data?.items ?? []
  const last = useCount("team-repositories", query.data?.items.length, 1)
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["config-sync"] })
  return (
    <section className="flex flex-col gap-3">
      <div className="flex flex-col gap-1">
        <SectionHeading
          title="Team repositories"
          action={
            <Button variant="outline" size="lg" onClick={() => setConnecting(true)}>
              <PlusIcon data-icon="inline-start" />
              Connect a repository
            </Button>
          }
        />
        <p className="text-xs text-muted-foreground sm:text-sm">
          Change files in the repository. Machines pick them up on the next sync.
        </p>
      </div>
      <div className="flex flex-col border-t border-divider">
        <KeptPart name="team-changed">
          {loading
            ? undefined
            : items.some(changed) && (
                <SignInChanged byToken={Boolean(tokenUrl)}>
                  Connect the team’s repositories again so that they go on syncing. The files on machines stay.
                </SignInChanged>
              )}
        </KeptPart>
        {query.isError ? (
          <LoadError what="team repositories" error={query.error} retry={() => query.refetch()} />
        ) : loading ? (
          Array.from({ length: Math.max(1, last) }, (_, index) => (
            <div key={index} className="flex h-14.25 items-center gap-3 border-b border-divider">
              <div className="min-w-0 flex-1">
                <TextSkeleton className="w-48" />
              </div>
              <TextSkeleton line="max-lg:hidden" className="w-60" />
              <TextSkeleton line="max-sm:hidden" className="w-20" />
              <Skeleton className="h-8 w-32" />
              <div className="w-8" />
            </div>
          ))
        ) : items.length === 0 ? (
          <p className="border-b border-divider py-3 text-sm text-muted-foreground">
            Connect the repositories the team’s machines take their files from. Which machines use one is in the access
            policy, under <code className="font-mono text-code">config_sync</code>.
          </p>
        ) : (
          items.map((repository) => (
            <Repository
              changed={changed(repository)}
              connectFirst={changed(repository) && !tokenUrl && !usable}
              key={repository.repository_id}
              team={team}
              repository={repository}
              newToken={tokenUrl && repository.provider === "github" ? () => setConnecting(repository) : undefined}
              onChange={refresh}
            />
          ))
        )}
        {connecting && tokenUrl && (again || source === "github") ? (
          <TokenDialog
            title={again ? `New token for ${again.display_name}` : "Connect a repository"}
            url={tokenUrl}
            choose={again ? again.display_name : "the team’s config repository and no other"}
            contents="Read-only"
            note="The team’s machines get this token to read the repository. It ends when its maker loses access on GitHub."
            close={() => setConnecting(undefined)}
            source={!again && toggle}
            run={(token) => connectTeamToken(team, token, again?.repository_id).then(refresh)}
          />
        ) : (
          connecting && (
            <ConnectDialog
              team={team}
              source={source}
              toggle={toggle}
              onClose={() => setConnecting(undefined)}
              onDone={() => {
                setConnecting(undefined)
                void refresh()
              }}
            />
          )
        )}
      </div>
    </section>
  )
}

function Repository({
  team,
  repository,
  changed,
  connectFirst,
  newToken,
  onChange,
}: {
  team: string
  repository: TeamRepository
  /** The server's way to GitHub is another one since. */
  changed: boolean
  /** Your own GitHub account has to be connected first; coming back from GitHub goes on with this repository. */
  connectFirst: boolean
  /** Asks for a new access token; undefined with a GitHub app. */
  newToken?: () => void
  onChange: () => unknown
}) {
  const [removing, setRemoving] = useState(false)
  const again = useMutation({
    mutationFn: () => connectTeamRepository(team, repository.repository_id),
    onSuccess: onChange,
  })
  const me = useApiQuery(meQuery).data?.id ?? ""
  const own = useApiQuery(githubStatusQuery).data?.accounts[0]?.id
  const connect = useGitHubConnect(teamReconnectPath(team, repository.repository_id, me))
  const leaving = connect.isPending || connect.isSuccess
  const ended = changed || repository.state === "ended"
  return (
    <div className="flex flex-col gap-2 border-b border-divider py-2 text-sm" data-team-repository={repository.state}>
      <div className="flex min-h-10 items-center gap-3">
        <div className="flex min-w-0 flex-1">
          {repository.provider === "git" ? (
            <span className="min-w-0 truncate">
              <span className="font-medium">{repository.display_name}</span>{" "}
              <span className="text-muted-foreground max-md:hidden">{repository.url}</span>
            </span>
          ) : (
            <a
              href={repository.url}
              target="_blank"
              rel="noreferrer noopener"
              className="min-w-0 truncate font-medium underline-offset-4 hover:underline"
            >
              {repository.display_name}
            </a>
          )}
        </div>
        {ended ? (
          <span className="truncate text-destructive max-sm:hidden">
            {changed ? "Not connected" : "Paperboat lost access on GitHub"}
          </span>
        ) : (
          <span className="truncate text-muted-foreground max-lg:hidden">
            Connected {repository.connected_by && `by ${repository.connected_by} · `}
            <Time iso={repository.connected_at} relative />
          </span>
        )}
        {repository.provider === "github" && (
          <span className="hidden text-muted-foreground sm:inline">{machineCount(repository.machine_count)}</span>
        )}
        {ended ? (
          <Button
            variant="outline"
            disabled={again.isPending || leaving}
            onClick={newToken ?? (() => (connectFirst ? connect.mutate(own) : again.mutate()))}
          >
            {leaving
              ? "Opening GitHub…"
              : again.isPending
                ? "Connecting…"
                : connectFirst
                  ? "Connect GitHub"
                  : newToken
                    ? "Paste a new token"
                    : "Connect again"}
          </Button>
        ) : (
          <Button
            variant="outline"
            nativeButton={false}
            render={<Link href={allowRuleHref(team, "config_sync", repository.repository_id)} />}
          >
            Assign machines
          </Button>
        )}
        <DropdownMenu>
          <DropdownMenuTrigger
            render={<Button variant="ghost" size="icon-lg" aria-label={`Actions for ${repository.display_name}`} />}
          >
            <DotsThreeVerticalIcon weight="bold" className="size-4" />
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="w-40">
            {newToken && (
              <DropdownMenuItem onClick={newToken}>
                <KeyIcon /> New token
              </DropdownMenuItem>
            )}
            <DropdownMenuItem variant="destructive" onClick={() => setRemoving(true)}>
              <TrashIcon /> Remove
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      {(again.error ?? connect.error) && (
        <p className="text-destructive">
          <ErrorMessage error={again.error ?? connect.error} />
        </p>
      )}
      {removing && (
        <ConfirmAction
          open
          onOpenChange={setRemoving}
          title={`Remove ${repository.display_name}?`}
          description={
            <>
              {repository.provider === "git"
                ? "The policy gives it to no machine any more. A machine that already syncs from it keeps its own connection, unless the policy allows no other repository."
                : machinesStop(repository.machine_count)}
              {repository.access_token && (
                <>
                  {" "}
                  You can <GitHubTokensLink repository={repository}>delete its key</GitHubTokensLink> on GitHub.
                </>
              )}
            </>
          }
          action="Remove"
          pending="Removing…"
          mutation={{ mutationFn: () => removeTeamRepository(team, repository.repository_id), onSuccess: onChange }}
        />
      )}
    </div>
  )
}

const machineCount = (count: number) => `${count} ${count === 1 ? "machine" : "machines"}`

/**
 * One of your own GitHub accounts shows a repository is yours to give; after that the team holds it. Any other is given by
 * its address, and each machine reads it with its own credentials.
 */
function ConnectDialog({
  team,
  source,
  toggle,
  onClose,
  onDone,
}: {
  team: string
  source: "github" | "git"
  toggle: ReactNode
  onClose: () => void
  onDone: () => void
}) {
  const github = useApiQuery(githubStatusQuery)
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>Connect a repository</DialogTitle>
        {toggle}
        <p className="text-sm text-muted-foreground">
          {source === "git"
            ? "Each machine reads it with its own credentials. Paperboat gets none."
            : "The team reads it through GitHub, so members need no account or key of their own."}
        </p>
        {source === "git" ? (
          <GitUrlForm connect={(body) => connectTeamAddress(team, body)} onDone={onDone} onCancel={onClose} />
        ) : github.isError ? (
          <LoadError what="your GitHub accounts" error={github.error} retry={() => github.refetch()} />
        ) : !github.data ? (
          <TextSkeleton line="my-3 text-sm" className="w-48" />
        ) : github.data.accounts.length > 0 ? (
          <GitHubPicker connect={(candidate) => connectTeamRepository(team, candidate.external_id)} onDone={onDone} />
        ) : (
          <ConnectGitHubPrompt message="Connect your GitHub account to show that a repository is yours to give. The team keeps the repository if you leave." />
        )}
      </DialogContent>
    </Dialog>
  )
}
