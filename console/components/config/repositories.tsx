"use client"

import { PlusIcon } from "@phosphor-icons/react"
import { useMutation, useQueries, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { ApiError, useApiQuery, type Schemas } from "@/lib/api"
import {
  configRepositoriesPageSize,
  configRepositoriesQuery,
  connectRepository,
  disconnectRepository,
  repositoryCandidatesQuery,
  type ConfigRepository,
  type RepositoryCandidate,
} from "@/lib/config-sync"
import { githubStatusQuery } from "@/lib/github"
import { useCount, useLastCount } from "@/lib/last-count"
import { usePageParam } from "@/lib/use-page-param"
import { useConnectGitHub } from "@/components/github/github-token"
import { FieldName } from "@/components/fields"
import { ListPager } from "@/components/list-pager"
import { LoadError } from "@/components/load-error"
import { ConfirmAction } from "@/components/list-toolbar"
import { Section } from "@/components/section"
import { pickerOption } from "@/components/crumb-picker"
import { Button } from "@/components/button"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/command"
import { Dialog, DialogContent, DialogFooter, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"
import { KeptPart } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"

/** The Git repositories your machines can sync config with: connect one, disconnect one. */
export function ConfigRepositories() {
  const queryClient = useQueryClient()
  const pages = usePageParam("config-repositories")
  const query = useApiQuery(configRepositoriesQuery(pages.page))
  const [connecting, setConnecting] = useShellState("config/repositories.tsx:connecting", false)
  const [removing, setRemoving] = useState<ConfigRepository | null>(null)
  const items = query.data?.items ?? []
  const lastRows = useLastCount("config-repositories", query.data?.items.length)
  const loading =
    lastRows === 0 ? (
      <div className="border-b border-divider py-3">
        <TextSkeleton className="w-48" />
      </div>
    ) : (
      Array.from({ length: lastRows ?? 1 }, (_, row) => (
        <div key={row} className="flex min-h-12 items-center gap-4 border-b border-divider">
          <div className="min-w-0 flex-1">
            <TextSkeleton className="w-48" />
          </div>
          <div className="flex-1 max-sm:hidden">
            <TextSkeleton className="w-48" />
          </div>
          <TextSkeleton line="max-sm:hidden" className="w-32" />
          <Skeleton className="h-8 w-22" />
        </div>
      ))
    )
  return (
    <Section
      title="Repositories"
      action={
        <Button variant="outline" size="lg" onClick={() => setConnecting(true)}>
          <PlusIcon data-icon="inline-start" />
          Connect a repository
        </Button>
      }
    >
      {query.isError ? (
        <LoadError what="repositories" error={query.error} retry={() => query.refetch()} instead={loading} />
      ) : !query.data ? (
        loading
      ) : items.length === 0 ? (
        <p className="border-b border-divider py-3 text-sm text-muted-foreground">No repositories connected.</p>
      ) : (
        items.map((repository) => (
          <div
            key={repository.id}
            className="flex min-h-12 items-center justify-between gap-4 border-b border-divider text-sm"
          >
            <div className="flex min-w-0 flex-1 items-center gap-4">
              <span
                className="min-w-0 truncate font-medium sm:flex-1"
                title={repository.display_name || repository.external_ref}
              >
                {repository.display_name || repository.external_ref}
              </span>
              <span className="min-w-0 flex-1 truncate text-muted-foreground max-sm:hidden">
                {repository.provider === "github"
                  ? "GitHub"
                  : repository.display_name
                    ? repository.external_ref
                    : "Git"}
              </span>
            </div>
            <div className="flex shrink-0 items-center gap-4">
              <span className="hidden text-muted-foreground sm:inline">{usedBy(repository.machine_count ?? 0)}</span>
              {repository.team_id ? (
                // The team's connection reads it: its owners and admins remove it in the team.
                <span className="text-muted-foreground">Team</span>
              ) : (
                <Button variant="outline" onClick={() => setRemoving(repository)}>
                  Disconnect
                </Button>
              )}
            </div>
          </div>
        ))
      )}
      {query.data && (
        <ListPager
          page={pages.page}
          size={configRepositoriesPageSize}
          total={query.data.pagination.total}
          go={pages.go}
        />
      )}
      {connecting && <ConnectDialog onClose={() => setConnecting(false)} />}
      {removing && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setRemoving(null)}
          title={`Disconnect ${removing.display_name || removing.external_ref}?`}
          description="Machines using it stop syncing. The repository itself is not touched."
          action="Disconnect"
          pending="Disconnecting…"
          mutation={{
            mutationFn: () => disconnectRepository(removing.id),
            onSuccess: () => queryClient.invalidateQueries({ queryKey: ["config-sync"] }),
          }}
        />
      )}
    </Section>
  )
}

const usedBy = (count: number) =>
  count === 0 ? "Not used" : `Used by ${count} ${count === 1 ? "machine" : "machines"}`

/** `url` and `branch` open it on a Git URL already filled in (a policy rule's repository). */
export function ConnectDialog({ onClose, url, branch }: { onClose: () => void; url?: string; branch?: string }) {
  const queryClient = useQueryClient()
  // GitHub repositories can be picked once a GitHub account is connected; any Git URL always works.
  const accounts = useApiQuery(githubStatusQuery).data?.accounts.length
  const last = useLastCount("github-accounts", accounts)
  const linked = (accounts ?? last ?? 0) > 0
  const [chosen, setSource] = useShellState<"github" | "git">("config/repositories.tsx:chosen", "github")
  const source = url || !linked ? "git" : chosen
  const done = () => {
    void queryClient.invalidateQueries({ queryKey: ["config-sync"] })
    onClose()
  }
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>Connect a repository</DialogTitle>
        {linked && !url && <SourceToggle source={source} onChange={setSource} />}
        {source === "github" ? (
          <GitHubPicker
            connect={(candidate) =>
              connectRepository({
                provider: "github",
                external_ref: candidate.external_id,
                display_name: candidate.display_name,
                branch: candidate.default_branch || "main",
              })
            }
            onDone={done}
          />
        ) : (
          <GitUrlForm url={url} branch={branch} onDone={done} onCancel={onClose} />
        )}
      </DialogContent>
    </Dialog>
  )
}

/** Where a repository is: picked from GitHub, or any other by its address. */
export function SourceToggle({
  source,
  onChange,
}: {
  source: "github" | "git"
  onChange: (source: "github" | "git") => void
}) {
  return (
    <ToggleGroup
      value={[source]}
      onValueChange={(value) => value[0] && onChange(value[0] as "github" | "git")}
      variant="segmented"
    >
      <ToggleGroupItem value="github">GitHub</ToggleGroupItem>
      <ToggleGroupItem value="git">Git URL</ToggleGroupItem>
    </ToggleGroup>
  )
}

/**
 * The private repositories of all your GitHub accounts: a search box over a list that scrolls inside the dialog (the server's pages
 * are added as you ask for more); choosing a row shows Connect on it.
 */
export function GitHubPicker({
  connect: add,
  onDone,
}: {
  connect: (candidate: RepositoryCandidate) => Promise<unknown>
  onDone: () => void
}) {
  const [cursors, setCursors] = useState([""])
  const [picked, setPicked] = useState("")
  const pages = useQueries({ queries: cursors.map((cursor) => repositoryCandidatesQuery(cursor)) })
  const connect = useMutation({ mutationFn: add, onSuccess: onDone })
  const failed = pages.find((page) => page.isError)
  const last = pages[pages.length - 1]
  const next = last.data?.next_cursor
  // Two accounts can reach one repository: it is listed once.
  const items = [
    ...new Map(pages.flatMap((page) => page.data?.items ?? []).map((item) => [item.external_id, item])).values(),
  ]
  const found = useCount("github-repositories", pages[0].data && Math.min(items.length, 20), 5)
  const missing = pages.flatMap((page) => page.data?.failed_accounts ?? [])
  if (failed?.error instanceof ApiError && failed.error.code === "github_required")
    return <ConnectGitHubPrompt message={failed.error.message} />
  if (failed)
    return (
      <p className="py-3 text-sm text-muted-foreground">
        <ErrorMessage error={failed.error} />
      </p>
    )
  if (!pages[0].data)
    return (
      <div className="flex min-h-0 flex-col gap-3" inert>
        <KeptPart name="github-failed" />
        <Command className="rounded-md bg-surface">
          <CommandInput placeholder="Search repositories" />
          <CommandList className="max-h-72">
            <CommandGroup>
              {Array.from({ length: found }, (_, row) => (
                <CommandItem key={row} value={String(row)} className={pickerOption}>
                  <TextSkeleton line="" className="w-40" />
                </CommandItem>
              ))}
            </CommandGroup>
          </CommandList>
        </Command>
      </div>
    )
  if (items.length === 0)
    return missing.length > 0 ? (
      <FailedAccounts accounts={missing} />
    ) : (
      <p className="py-3 text-sm text-muted-foreground">No private repositories found on GitHub.</p>
    )
  return (
    <div className="flex min-h-0 flex-col gap-3">
      <KeptPart name="github-failed">{missing.length > 0 && <FailedAccounts accounts={missing} />}</KeptPart>
      <Command className="rounded-md bg-surface">
        <CommandInput placeholder="Search repositories" />
        <CommandList className="max-h-72">
          <CommandEmpty>No repository matches.</CommandEmpty>
          <CommandGroup>
            {items.map((candidate) => (
              <CommandItem
                key={candidate.external_id}
                value={candidate.display_name}
                className={pickerOption}
                onSelect={() => setPicked(candidate.external_id)}
              >
                <span className="min-w-0 flex-1 truncate">{candidate.display_name}</span>
                {picked === candidate.external_id && (
                  <Button disabled={connect.isPending} onClick={() => connect.mutate(candidate)}>
                    {connect.isPending ? "Connecting…" : "Connect"}
                  </Button>
                )}
              </CommandItem>
            ))}
          </CommandGroup>
        </CommandList>
      </Command>
      {connect.isError && (
        <p className="text-sm text-destructive">
          <ErrorMessage error={connect.error} />
        </p>
      )}
      {next && (
        <Button
          variant="secondary"
          className="self-start"
          disabled={last.isFetching}
          onClick={() => setCursors([...cursors, next])}
        >
          {last.isFetching ? "Loading…" : "Load more repositories"}
        </Button>
      )}
    </div>
  )
}

/** The accounts whose repositories are missing from the list, each with what repairs it. */
function FailedAccounts({ accounts }: { accounts: Schemas["GitHubAccountFailure"][] }) {
  const connect = useConnectGitHub("/config")
  const { leaving } = connect
  return (
    <div className="flex flex-col gap-2 text-sm">
      {accounts.map((account) => (
        <div key={account.account_id} className="flex items-center gap-3">
          <p className="min-w-0 flex-1 text-destructive">
            <span className="font-medium">{account.login}</span>: {account.message}
          </p>
          {account.code !== "provider_unavailable" && (
            <Button variant="outline" disabled={leaving} onClick={() => connect.start(account.account_id)}>
              {leaving && connect.account === account.account_id
                ? "Opening GitHub…"
                : account.code === "github_app_not_installed"
                  ? "Install app"
                  : "Reconnect"}
            </Button>
          )}
        </div>
      ))}
      {connect.dialog}
      {connect.error && (
        <p className="text-destructive">
          <ErrorMessage error={connect.error} />
        </p>
      )}
    </div>
  )
}

/** Nothing to list until a GitHub account is connected. */
export function ConnectGitHubPrompt({ message }: { message: string }) {
  const connect = useConnectGitHub("/config")
  return (
    <div className="flex flex-col items-start gap-3 text-sm">
      <p className="text-muted-foreground">{message}</p>
      <Button size="lg" disabled={connect.leaving} onClick={() => connect.start()}>
        {connect.leaving ? "Opening GitHub…" : "Connect GitHub"}
      </Button>
      {connect.dialog}
      {connect.error && (
        <p className="text-destructive">
          <ErrorMessage error={connect.error} />
        </p>
      )}
    </div>
  )
}

/** `connect` gives the repository to a team; without it, it is your own. */
export function GitUrlForm(props: {
  url?: string
  branch?: string
  connect?: (body: Parameters<typeof connectRepository>[0]) => Promise<unknown>
  onDone: () => void
  onCancel: () => void
}) {
  const { onDone, onCancel, connect: add = connectRepository } = props
  const draft = `config/repositories.tsx:${props.connect ? "team:" : ""}`
  const [url, setUrl] = useShellState(`${draft}url:${props.url ?? ""}`, props.url ?? "")
  const [name, setName] = useShellState(`${draft}name`, "")
  const [branch, setBranch] = useShellState(`${draft}branch:${props.url ?? ""}`, props.branch || "main")
  const connect = useMutation({
    mutationFn: (): Promise<unknown> =>
      add({
        provider: "git",
        external_ref: url.trim(),
        branch: branch.trim() || "main",
        ...(name.trim() && { display_name: name.trim() }),
      }),
    onSuccess: onDone,
  })
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        if (url.trim()) connect.mutate()
      }}
    >
      <Field className="gap-1.5">
        <FieldLabel htmlFor="repository-url">Repository URL</FieldLabel>
        <Input id="repository-url" autoFocus value={url} onChange={(event) => setUrl(event.target.value)} />
      </Field>
      <Field className="gap-1.5">
        <FieldName htmlFor="repository-name" optional>
          Name
        </FieldName>
        <Input id="repository-name" value={name} onChange={(event) => setName(event.target.value)} />
      </Field>
      <Field className="gap-1.5">
        <FieldLabel htmlFor="repository-branch">Branch</FieldLabel>
        <Input id="repository-branch" value={branch} onChange={(event) => setBranch(event.target.value)} />
      </Field>
      {connect.isError && (
        <p className="text-sm text-destructive">
          <ErrorMessage error={connect.error} />
        </p>
      )}
      <DialogFooter>
        <Button type="button" variant="outline" size="lg" onClick={onCancel}>
          Cancel
        </Button>
        <Button type="submit" size="lg" disabled={!url.trim() || connect.isPending}>
          {connect.isPending ? "Connecting…" : "Connect"}
        </Button>
      </DialogFooter>
    </form>
  )
}
