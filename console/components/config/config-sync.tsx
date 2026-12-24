"use client"

import { HoverTip } from "@/components/hover-tip"
import { ArrowsClockwiseIcon, CaretRightIcon, WarningCircleIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useDeferredValue, useState } from "react"
import { useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { useFeature } from "@/lib/features"
import { useQuery } from "@tanstack/react-query"
import { cursorPageSize } from "@/lib/cursor-pages"
import { usePageParam } from "@/lib/use-page-param"
import { useWorkspaceId } from "@/lib/workspace"
import { ListPager } from "@/components/list-pager"
import {
  actionLabels,
  configRuleQuery,
  configStatusQuery,
  directionLabels,
  errorDetail,
  reasonLabel,
  sourceLabels,
  syncState,
  type ConfigEnvironment,
  type ConfigPath,
} from "@/lib/config-sync"
import { formatBytes } from "@/lib/format"
import { useLastCount } from "@/lib/last-count"
import { GitHubConnection } from "@/components/config/github-connection"
import { ConfigRepositories, ConnectDialog } from "@/components/config/repositories"
import { applyCommand, StartSync, useOwnMachine } from "@/components/config/start-sync"
import { TeamRepositories } from "@/components/config/team-repositories"
import { canApprove, canForce, SyncActions } from "@/components/config/sync-actions"
import { useListScope } from "@/components/list-scope"
import { ListToolbar } from "@/components/list-toolbar"
import { Detail } from "@/components/detail"
import { useCurrentMachine } from "@/components/machine-shell"
import { StatusDot } from "@/components/status-dot"
import { SchemaHelp } from "@/components/schema-help"
import { Section, SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { CommandBlock } from "@/components/command-block"
import { EmptySkeleton, TableRowsSkeleton } from "@/components/skeletons"
import { LoadError } from "@/components/load-error"
import { useShellState } from "@/lib/use-shell-state"
import { ListHead, ListTable } from "@/components/list-table"

/** The machine page's Config sync tab. */
export function MachineConfigSync() {
  return <ConfigSync machine={useCurrentMachine()} />
}

/**
 * Which machines sync config files with a Git repository, and how that's going. Read-only:
 * conflicts are reported here and resolved on the machine.
 */
export function ConfigSync({ machine: tabMachine }: { machine?: Machine }) {
  const { scope, machine } = useListScope(tabMachine)
  // Your GitHub accounts and repositories belong to Personal; a team shows the ones it connected instead.
  const workspace = useWorkspace()
  const personal = workspace?.kind !== "team"
  // A team's owners and admins connect its repositories with their own GitHub accounts, so they see them here too.
  const teamAdmin = workspace?.kind === "team" && (workspace.role === "owner" || workspace.role === "admin")
  // Without the server's GitHub app a repository is added by its Git address only; team repositories are read through it.
  const github = useFeature("github")
  const [search, setSearch] = useShellState("config/config-sync.tsx:search", "")
  const q = useDeferredValue(search.trim())
  const pages = usePageParam(`${q}|${scope ?? ""}`)
  // All machines: the ones that sync lead; the ones that don't are folded below (server `state` groups).
  const ws = workspace?.id ?? ""
  const listed = useApiQuery({
    ...configStatusQuery({
      workspace: ws,
      q,
      machine: scope ?? undefined,
      state: scope ? undefined : "configured",
      page: pages.page,
    }),
    enabled: Boolean(workspace),
  })
  // A team lists the machines on its repositories. A machine of the team can sync its owner's own one instead,
  // which its page says too.
  const own = Boolean(scope) && !personal && listed.data?.total === 0
  const ownStatus = useApiQuery({
    ...configStatusQuery({ workspace: "personal", q, machine: scope ?? undefined, page: 1 }),
    enabled: own,
  })
  const status = own ? ownStatus : listed
  const [idleAt, setIdleAt] = useState({ q, page: 1 })
  const idlePage = idleAt.q === q ? idleAt.page : 1 // a new search starts at page 1
  const idle = useApiQuery({
    ...configStatusQuery({ workspace: ws, q, state: "disabled", page: idlePage }),
    refetchInterval: 60_000, // machines that don't sync change only when someone sets them up
    enabled: Boolean(workspace) && !scope,
  })
  const conflicts = useApiQuery({
    ...configStatusQuery({ workspace: ws, state: "conflict" }),
    enabled: Boolean(workspace) && !scope,
  })
  const environments = status.data?.items ?? []
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(
    `config:${workspaceId}:${scope ?? ""}:${q}:${pages.page}`,
    status.data ? environments.length : undefined,
  )

  // Remembered, so the notice above the list and the line below it are there before the answer is.
  const lastConflicts = useLastCount(`config-conflicts:${workspaceId}`, conflicts.data?.total)
  const lastIdle = useLastCount(`config-idle:${workspaceId}`, idle.data && !q ? idle.data.total : undefined)

  if (status.isPending && scope) return lastRows ? <MachineSyncSkeleton /> : <EmptySkeleton />
  if (status.isError) return <LoadError what="config sync" error={status.error} retry={() => status.refetch()} />

  if (scope) {
    return environments[0] ? (
      <MachineSync environment={environments[0]} machine={machine} />
    ) : (
      <NotSetUp name={machine?.alias ?? "This machine"} machine={machine} />
    )
  }
  return (
    <div className="flex flex-col gap-10">
      {status.isPending || status.data.total || q || idle.data?.total ? (
        <AllMachines
          loading={status.isPending}
          lastRows={lastRows}
          environments={environments}
          total={status.data?.total ?? 0}
          page={pages.page}
          go={pages.go}
          conflicted={conflicts.data?.total ?? lastConflicts ?? 0}
          search={search}
          setSearch={setSearch}
          idle={{
            environments: idle.data?.items ?? [],
            total: idle.data?.total ?? lastIdle ?? 0,
            page: idlePage,
            go: (page) => setIdleAt({ q, page }),
          }}
        />
      ) : (
        <NotSetUp />
      )}
      {github && teamAdmin && <TeamRepositories team={workspace.id} />}
      {personal && <ConfigRepositories />}
      {github && (personal || teamAdmin) && <GitHubConnection />}
    </div>
  )
}

function NotSetUp({ name, machine }: { name?: string; machine?: Machine }) {
  return (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <ArrowsClockwiseIcon />
        </EmptyMedia>
        <EmptyTitle>{name ? `${name} doesn’t sync config` : "No machine syncs config yet"}</EmptyTitle>
        <EmptyDescription>
          Keep your shell and editor settings in a Git repository, the same on every machine.
          {!machine && " Set it up on a machine:"}
        </EmptyDescription>
      </EmptyHeader>
      <EmptyContent className="w-full max-w-sm">
        {machine ? <StartSync machine={machine} /> : <CommandBlock command="pb config sync init" />}
        <SchemaHelp file="config-sync" />
      </EmptyContent>
    </Empty>
  )
}

function AllMachines(props: {
  loading: boolean
  /** Rows the list had last time, for its loading state. */
  lastRows?: number
  environments: ConfigEnvironment[]
  total: number
  page: number
  go: (page: number) => void
  conflicted: number
  search: string
  setSearch: (value: string) => void
  /** Machines that don't sync config, folded below the rest. */
  idle: { environments: ConfigEnvironment[]; total: number; page: number; go: (page: number) => void }
}) {
  const { loading, environments, total, page, go, conflicted, search, setSearch, idle } = props
  const [showIdle, setShowIdle] = useShellState("config/config-sync.tsx:showIdle", false)
  return (
    <section className="flex flex-col gap-4">
      {conflicted > 0 && (
        <div className="flex items-start gap-3 rounded-lg bg-surface p-4 text-sm">
          <WarningCircleIcon weight="fill" className="mt-0.5 size-4 shrink-0 text-warning" />
          <div className="flex min-w-0 flex-1 flex-col gap-0.5">
            <p className="font-medium">
              {conflicted === 1
                ? "Files on a machine changed in two places"
                : `Files on ${conflicted} machines changed in two places`}
            </p>
            <p className="text-muted-foreground">
              These files changed on the machine and in the repository. Open the machine to choose which to keep.
            </p>
          </div>
        </div>
      )}
      <ListToolbar search={{ value: search, onChange: setSearch, placeholder: "Search machines" }}>
        <SchemaHelp file="config-sync" />
      </ListToolbar>
      {loading || total > 0 || search ? (
        <MachineTable
          loading={loading}
          lastRows={props.lastRows}
          environments={environments}
          total={total}
          page={page}
          go={go}
        />
      ) : (
        <div className="flex flex-col gap-2 border-b border-divider py-3 text-sm text-muted-foreground">
          <p>No machine syncs config yet. Set it up on a machine:</p>
          <CommandBlock command="pb config sync init" />
        </div>
      )}
      {idle.total > 0 && (
        <div className="flex flex-col gap-3">
          <Button
            variant="ghost"
            className="self-start px-0 text-muted-foreground"
            onClick={() => setShowIdle(!showIdle)}
          >
            <CaretRightIcon data-icon="inline-start" className={showIdle ? "rotate-90" : undefined} />
            Not syncing · {idle.total}
          </Button>
          {showIdle && (
            <MachineTable
              loading={false}
              environments={idle.environments}
              total={idle.total}
              page={idle.page}
              go={idle.go}
            />
          )}
        </div>
      )}
    </section>
  )
}

function MachineTable(props: {
  loading: boolean
  lastRows?: number
  environments: ConfigEnvironment[]
  total: number
  page: number
  go: (page: number) => void
}) {
  const { loading, environments, total, page, go } = props
  return (
    <>
      <ListTable>
        <colgroup>
          <col className="md:w-[16%]" />
          <col className="hidden md:table-column" />
          <col className="hidden w-[17%] xl:table-column" />
          <col className="hidden w-[12%] xl:table-column" />
          <col className="hidden w-[8%] sm:table-column" />
          <col className="w-[45%] sm:w-[20%]" />
          <col className="hidden w-36 sm:table-column" />
        </colgroup>
        <ListHead>
          <th>Machine</th>
          <th className="hidden md:table-cell">Repository</th>
          <th className="hidden xl:table-cell">Direction</th>
          <th className="hidden xl:table-cell">Chosen by</th>
          <th className="hidden text-right sm:table-cell">Files</th>
          <th>Status</th>
          <th className="hidden sm:table-cell">Last synced</th>
        </ListHead>
        <tbody className="divide-y divide-divider border-b border-divider">
          {loading && (
            <TableRowsSkeleton
              rows={props.lastRows ?? 4}
              columns={[
                { bar: "w-28", second: "w-20 md:hidden" },
                { className: "hidden md:table-cell", bar: "w-40" },
                { className: "hidden xl:table-cell", bar: "w-20" },
                { className: "hidden xl:table-cell", bar: "w-16" },
                { className: "hidden text-right sm:table-cell", bar: "w-6" },
                { bar: "w-14" },
                { className: "hidden sm:table-cell", bar: "w-20" },
              ]}
            />
          )}
          {environments.map((environment) => {
            const state = syncState(environment)
            return (
              <tr
                key={environment.environment_id}
                className="group relative transition-colors hover:bg-surface [&>td]:h-14 [&>td]:px-3"
              >
                <td>
                  <span className="flex min-w-0 items-center gap-2">
                    <Link
                      href={`/machines/${encodeURIComponent(environment.machine_id)}/config`}
                      className="truncate-x min-w-0 font-medium trim-cap after:absolute after:inset-0"
                    >
                      {environment.alias}
                    </Link>
                    <HoverTip
                      label={state.label}
                      content={
                        <StatusDot online={state.ok} warn={state.attention} bad={state.danger} letters="small" />
                      }
                    />
                  </span>
                </td>
                <td className="hidden truncate text-muted-foreground md:table-cell" title={environment.repository_name}>
                  {environment.repository_name}
                </td>
                <td
                  className="hidden truncate text-muted-foreground xl:table-cell"
                  title={directionLabels[environment.mode ?? ""]}
                >
                  {directionLabels[environment.mode ?? ""]}
                </td>
                <td className="hidden truncate text-muted-foreground xl:table-cell">
                  {sourceLabels[environment.source ?? ""]}
                </td>
                <td className="hidden text-right text-muted-foreground tabular-nums sm:table-cell">
                  {environment.repository_name && environment.managed_path_count}
                </td>
                <td>
                  {!["In sync", "Syncing", "Offline", "Off"].includes(state.label) && (
                    <span
                      className={`block truncate ${state.danger ? "text-destructive" : "text-muted-foreground"}`}
                      title={state.label}
                    >
                      {state.label}
                    </span>
                  )}
                </td>
                <td className="hidden whitespace-nowrap text-muted-foreground sm:table-cell">
                  {environment.last_successful_sync_at ? (
                    <span className="relative z-10">
                      <Time iso={environment.last_successful_sync_at} relative />
                    </span>
                  ) : (
                    // Only a machine that syncs can say it never has.
                    environment.repository_name && "Never"
                  )}
                </td>
              </tr>
            )
          })}
        </tbody>
      </ListTable>
      <ListPager page={page} size={cursorPageSize} total={total} go={go} />
    </>
  )
}

function MachineSync({ environment, machine }: { environment: ConfigEnvironment; machine?: Machine }) {
  const workspace = useWorkspace()?.id ?? "personal"
  const source = environment.source
  const state = syncState(environment)
  const conflicts = environment.conflicts ?? []
  const review = environment.review ?? []
  const skipped = environment.skipped ?? []
  const rule = useQuery(configRuleQuery(environment.machine_id, workspace)).data
  // A policy that keeps the machine to its rule's repository leaves no other to choose.
  const locked = rule?.matched && !rule.allow_other_repository
  // Keeping one side of a conflict is explained once, above the conflicts.
  const actions = actionLabels(
    (environment.recovery_actions ?? []).filter(
      (action) => !(locked && action === "choose_repository") && !(conflicts.length && action.startsWith("keep_")),
    ),
  )
  const detail = errorDetail(environment)
  const mine = useOwnMachine(machine)
  return (
    <div className="flex flex-col gap-10">
      <div className="flex flex-col gap-1.5">
        <span
          className={`flex items-center gap-2 text-sm ${state.danger ? "text-destructive" : "text-muted-foreground"}`}
        >
          <StatusDot online={state.ok} warn={state.attention} className={state.danger ? "bg-destructive" : undefined} />
          {state.label}
          {environment.last_successful_sync_at && (
            <span className="text-muted-foreground">
              · last synced <Time iso={environment.last_successful_sync_at} relative />
            </span>
          )}
        </span>
        {detail && <p className="text-sm">{detail}</p>}
        {actions.length > 0 && <p className="text-sm text-muted-foreground">To fix: {actions.join("; ")}.</p>}
      </div>

      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          <Detail label="Repository">{environment.repository_name}</Detail>
          <Detail label="Chosen by">{sourceLabels[source ?? ""]}</Detail>
          <Detail label="Direction">{directionLabels[environment.mode ?? ""]}</Detail>
          <Detail label="Files synced">{String(environment.managed_path_count)}</Detail>
          <Detail label="Updates">{environment.automatic_updates ? "Automatic" : "After approval"}</Detail>
          <Detail label="Last synced">
            {environment.last_successful_sync_at && <Time iso={environment.last_successful_sync_at} />}
          </Detail>
          <Detail label="Last attempt">
            {environment.last_attempt_at && <Time iso={environment.last_attempt_at} relative />}
          </Detail>
        </dl>
      </section>

      {machine && !environment.repository_name && (
        <section className="flex flex-col gap-3">
          <SectionHeading title="Start syncing" />
          <StartSync machine={machine} />
        </section>
      )}

      <PolicyRule
        machineId={environment.machine_id}
        workspace={workspace}
        source={source}
        mine={mine}
        // Without a repository yet, Start syncing above already has the command.
        apply={environment.repository_name ? applyCommand(environment.alias) : undefined}
      />

      <SyncActions environment={environment} />

      {conflicts.length > 0 && (
        <PathList
          title="Conflicts"
          paths={conflicts}
          note={`These files changed on the machine and in the repository. To choose file by file, run this on the machine with --keep machine or --keep repository.${
            canForce(environment) ? " Pull or Push above replaces every file instead." : ""
          }`}
          command={`pb config conflict resolve ${environment.alias} <path> --keep repository`}
        />
      )}
      {review.length > 0 && (
        <PathList
          title="Waiting for approval"
          paths={review}
          note={canApprove(environment) ? undefined : "Repository changes waiting for approval on the machine:"}
          command={canApprove(environment) ? undefined : "pb config approve"}
        />
      )}
      {skipped.length > 0 && <PathList title="Skipped" paths={skipped} />}
    </div>
  )
}

/** The loaded page's status line and details, for a machine that synced when it was last opened. */
function MachineSyncSkeleton() {
  return (
    <div className="flex flex-col gap-10">
      <Skeleton className="my-0.5 h-4 w-48" />
      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          {["Repository", "Chosen by", "Direction", "Files synced", "Updates", "Last synced", "Last attempt"].map(
            (label) => (
              <Detail key={label} label={label}>
                <Skeleton className="h-4 w-24" />
              </Detail>
            ),
          )}
        </dl>
      </section>
    </div>
  )
}

/** The policy rule that picks this machine's repository, when one matches. */
function PolicyRule(props: { machineId: string; workspace: string; source?: string; mine: boolean; apply?: string }) {
  const { machineId, workspace, source, mine, apply } = props
  const [connecting, setConnecting] = useState(false)
  const rule = useQuery(configRuleQuery(machineId, workspace)).data
  if (!rule?.matched) return null
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading title="Policy rule" />
      <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
        <Detail label="Applies to">{rule.target}</Detail>
        <Detail label="Repository">{rule.repository}</Detail>
        <Detail label="Branch">{rule.branch || "main"}</Detail>
        <Detail label="Policy">{rule.team_id ? "Team policy" : "Your policy"}</Detail>
      </dl>
      {rule.read_only && <p className="text-sm text-muted-foreground">From the team, read only.</p>}
      {!rule.allow_other_repository && (
        <p className="text-sm text-muted-foreground">The team’s access policy chooses this machine’s repository.</p>
      )}
      {source === "machine" && (
        <p className="text-sm text-muted-foreground">This machine uses its own choice, which comes before the rule.</p>
      )}
      {source === "recipe" && (
        <p className="text-sm text-muted-foreground">
          This machine uses its recipe’s repository, which comes before the rule.
        </p>
      )}
      {rule.state === "connect_on_apply" && !mine && (
        <p className="text-sm text-muted-foreground">
          The repository isn’t connected yet. Its owner’s apply connects it.
        </p>
      )}
      {rule.state === "connect_on_apply" && mine && (
        <>
          <p className="text-sm text-muted-foreground">
            The repository isn’t connected yet. Applying connects it, or connect it first.
          </p>
          <Button variant="outline" size="lg" className="self-start" onClick={() => setConnecting(true)}>
            Connect a repository
          </Button>
          {connecting && (
            <ConnectDialog url={rule.repository} branch={rule.branch} onClose={() => setConnecting(false)} />
          )}
          {apply && <CommandBlock command={apply} />}
        </>
      )}
    </section>
  )
}

function PathList({
  title,
  paths,
  note,
  command,
}: {
  title: string
  paths: ConfigPath[]
  note?: string
  command?: string
}) {
  return (
    <Section title={title}>
      {note && (
        <div className="flex flex-col gap-2 border-b border-divider py-2 text-sm text-muted-foreground">
          <p>{note}</p>
          {command && <CommandBlock command={command} />}
        </div>
      )}
      {paths.map((path) => (
        <div key={path.path} className="flex min-h-11 items-center gap-4 border-b border-divider py-1 text-sm">
          <span className="min-w-0 flex-1 truncate font-mono text-code">{path.path}</span>
          {path.bytes !== undefined && (
            <span className="hidden shrink-0 text-muted-foreground tabular-nums sm:inline">
              {formatBytes(path.bytes)}
            </span>
          )}
          <span className="shrink-0 text-muted-foreground">{reasonLabel(path.reason)}</span>
        </div>
      ))}
    </Section>
  )
}
