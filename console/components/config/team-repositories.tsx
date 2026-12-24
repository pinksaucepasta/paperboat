"use client"

import { DotsThreeVerticalIcon, PlusIcon, TrashIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { useApiQuery } from "@/lib/api"
import {
  connectTeamRepository,
  machinesStop,
  removeTeamRepository,
  teamRepositoriesQuery,
  type TeamRepository,
} from "@/lib/config-sync"
import { githubStatusQuery } from "@/lib/github"
import { allowRuleHref } from "@/lib/policy-rule"
import { ConnectGitHubPrompt, GitHubPicker } from "@/components/config/repositories"
import { ErrorMessage } from "@/components/error-reference"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogTitle } from "@/components/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Skeleton } from "@/components/ui/skeleton"

/** The GitHub repositories a team's machines read through the team's own connection (owners and admins). */
export function TeamRepositories({ team }: { team: string }) {
  const queryClient = useQueryClient()
  const query = useApiQuery(teamRepositoriesQuery(team))
  const [connecting, setConnecting] = useState(false)
  const items = query.data?.items ?? []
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
        <p className="text-xs text-muted-foreground sm:text-sm">Change files in GitHub. Machines pick them up on the next sync.</p>
      </div>
      <div className="flex flex-col border-t border-divider">
        {query.isError ? (
          <LoadError what="team repositories" error={query.error} retry={() => query.refetch()} />
        ) : !query.data ? (
          <div className="flex min-h-14 items-center border-b border-divider">
            <Skeleton className="h-4 w-48" />
          </div>
        ) : items.length === 0 ? (
          <p className="border-b border-divider py-3 text-sm text-muted-foreground">
            Machines read a team repository without their owner needing GitHub. Which machines use it is in the access
            policy, under <code className="font-mono text-code">config_sync</code>.
          </p>
        ) : (
          items.map((repository) => (
            <Repository key={repository.repository_id} team={team} repository={repository} onChange={refresh} />
          ))
        )}
        {connecting && (
          <ConnectDialog
            team={team}
            onClose={() => setConnecting(false)}
            onDone={() => {
              setConnecting(false)
              void refresh()
            }}
          />
        )}
      </div>
    </section>
  )
}

function Repository({
  team,
  repository,
  onChange,
}: {
  team: string
  repository: TeamRepository
  onChange: () => unknown
}) {
  const [removing, setRemoving] = useState(false)
  const again = useMutation({
    mutationFn: () => connectTeamRepository(team, repository.repository_id),
    onSuccess: onChange,
  })
  const ended = repository.state === "ended"
  return (
    <div className="flex flex-col gap-2 border-b border-divider py-2 text-sm" data-team-repository={repository.state}>
      <div className="flex min-h-10 items-center gap-3">
        <div className="flex min-w-0 flex-1 flex-col">
          <a
            href={repository.url}
            target="_blank"
            rel="noreferrer noopener"
            className="max-w-full self-start truncate font-medium underline-offset-4 hover:underline"
          >
            {repository.display_name}
          </a>
          {ended ? (
            <span className="truncate text-xs text-destructive">Paperboat lost access on GitHub</span>
          ) : (
            <span className="truncate text-xs text-muted-foreground">
              <span className="sm:hidden">{machineCount(repository.machine_count)} · </span>
              <span className="max-sm:hidden">Connected {repository.connected_by && "by "}</span>
              {repository.connected_by && `${repository.connected_by} · `}
              <Time iso={repository.connected_at} relative />
            </span>
          )}
        </div>
        <span className="hidden text-muted-foreground sm:inline">{machineCount(repository.machine_count)}</span>
        {ended ? (
          <Button variant="outline" disabled={again.isPending} onClick={() => again.mutate()}>
            {again.isPending ? "Connecting…" : "Connect again"}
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
            <DropdownMenuItem variant="destructive" onClick={() => setRemoving(true)}>
              <TrashIcon /> Remove
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      {again.isError && (
        <p className="text-destructive">
          <ErrorMessage error={again.error} />
        </p>
      )}
      {removing && (
        <ConfirmAction
          open
          onOpenChange={setRemoving}
          title={`Remove ${repository.display_name}?`}
          description={machinesStop(repository.machine_count)}
          action="Remove"
          pending="Removing…"
          mutation={{ mutationFn: () => removeTeamRepository(team, repository.repository_id), onSuccess: onChange }}
        />
      )}
    </div>
  )
}

const machineCount = (count: number) => `${count} ${count === 1 ? "machine" : "machines"}`

/** One of your own GitHub accounts shows a repository is yours to give; after that the team holds it. */
function ConnectDialog({ team, onClose, onDone }: { team: string; onClose: () => void; onDone: () => void }) {
  const github = useApiQuery(githubStatusQuery)
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>Connect a repository</DialogTitle>
        <p className="text-sm text-muted-foreground">
          GitHub only: the team reads it through GitHub, so members need no account or key of their own.
        </p>
        {github.isError ? (
          <LoadError what="your GitHub accounts" error={github.error} retry={() => github.refetch()} />
        ) : !github.data ? (
          <Skeleton className="my-3 h-4 w-48" />
        ) : github.data.accounts.length > 0 ? (
          <GitHubPicker connect={(candidate) => connectTeamRepository(team, candidate.external_id)} onDone={onDone} />
        ) : (
          <ConnectGitHubPrompt message="Connect your GitHub account to show that a repository is yours to give. The team keeps the repository if you leave." />
        )}
      </DialogContent>
    </Dialog>
  )
}
