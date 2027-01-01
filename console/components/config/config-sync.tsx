"use client"

import { ListOrEmpty } from "@/components/list-or-empty"
import { HoverTip } from "@/components/hover-tip"
import { ArrowsClockwiseIcon, CaretRightIcon, WarningCircleIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useDeferredValue, useState } from "react"
import { ApiError, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { useFeature } from "@/lib/features"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { cursorPageSize } from "@/lib/cursor-pages"
import { usePageParam } from "@/lib/use-page-param"
import { useWorkspaceId } from "@/lib/workspace"
import { ListPager } from "@/components/list-pager"
import {
  actionLabels,
  answerTeamSyncRequest,
  configRuleQuery,
  configStatusQuery,
  directionLabels,
  errorDetail,
  reasonLabel,
  sourceLabels,
  syncState,
  teamRequestDetail,
  type ConfigEnvironment,
  type ConfigPath,
  type ConfigTeamSyncRequest,
} from "@/lib/config-sync"
import { formatBytes } from "@/lib/format"
import { useCount, useLastCount } from "@/lib/last-count"
import { GitHubConnection } from "@/components/config/github-connection"
import { ConfigRepositories, ConnectDialog } from "@/components/config/repositories"
import { ApplyCommand, LoadingStartSync, StartSync, useOwnMachine } from "@/components/config/start-sync"
import { TeamRepositories } from "@/components/config/team-repositories"
import { canApprove, canForce, SyncActions } from "@/components/config/sync-actions"
import { useListScope } from "@/components/list-scope"
import { ListToolbar } from "@/components/list-toolbar"
import { Detail } from "@/components/detail"
import { useCurrentMachine, useMachineLoading } from "@/components/machine-shell"
import { AcceptTeamSync, replacesSync } from "@/components/config/accept-team-sync"
import { StatusDot, WithDot } from "@/components/status-dot"
import { SchemaHelp } from "@/components/schema-help"
import { Section, SectionHeading, SettingRow } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { ErrorMessage } from "@/components/error-reference"
import { TextButton } from "@/components/text-button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { CommandBlock } from "@/components/command-block"
import { KeptPart } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"
import { LoadError } from "@/components/load-error"
import { Table } from "@/components/data-table"
import { useShellState } from "@/lib/use-shell-state"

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
  // Until the machine is known a stand-in has its place: the server knows nothing of that one, which says nothing here.
  const standIn = useMachineLoading()
  // Your GitHub accounts and repositories belong to Personal; a team shows the ones it connected instead.
  const workspace = useWorkspace()
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const personal = workspace ? workspace.kind !== "team" : workspaceId === "personal"
  // A team's owners and admins connect its repositories with their own GitHub accounts, so they see them here too.
  const teamAdmin =
    useCount("team-admin", workspace && Number(!personal && ["owner", "admin"].includes(workspace.role ?? ""))) === 1
  // Without a GitHub app a person, and a team, connects with an access token.
  const github = useFeature("github")
  const byToken = useFeature("github_token")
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
  // Rows without a repository come back under state=disabled even when a team request or failure needs attention.
  const lifted = (idlePage === 1 ? (idle.data?.items ?? []) : []).filter((row) =>
    Boolean(row.team_request || row.team_failure),
  )
  const liftedIds = new Set(lifted.map((row) => row.machine_id))
  const plainIdle = (idle.data?.items ?? []).filter((row) => !liftedIds.has(row.machine_id))
  const shownEnvironments = pages.page === 1 ? [...lifted, ...environments] : environments
  const shownTotal = (status.data?.total ?? 0) + lifted.length
  const plainIdleTotal = idle.data ? Math.max(0, idle.data.total - lifted.length) : undefined
  // The first page also has the machines a team's request or failure lifts out of the folded ones: it waits for both.
  const listing = status.isPending || (!scope && pages.page === 1 && idle.isPending)
  const lastRows = useLastCount(
    `config:${workspaceId}:${scope ?? ""}:${q}:${pages.page}`,
    listing || !status.data ? undefined : shownEnvironments.length,
  )

  // Remembered, so the line below the list is there before the answer is.
  const lastIdle = useLastCount(`config-idle:${workspaceId}`, idle.data && !q ? plainIdleTotal : undefined)

  if (status.isError && !standIn)
    return <LoadError what="config sync" error={status.error} retry={() => status.refetch()} />

  if (scope) {
    return (
      <ListOrEmpty
        isEmpty={standIn ? undefined : status.data && !environments[0]}
        empty={<NotSetUp name={machine?.alias ?? "This machine"} machine={machine} />}
      >
        {environments[0] ? (
          <MachineSync environment={environments[0]} machine={machine} />
        ) : (
          <MachineSyncSkeleton machine={machine} />
        )}
      </ListOrEmpty>
    )
  }
  return (
    <div className="flex flex-col gap-10">
      <ListOrEmpty
        isEmpty={q ? false : status.data && (status.data.total ? false : idle.data && !idle.data.total)}
        empty={<NotSetUp />}
      >
        <AllMachines
          loading={listing}
          lastRows={lastRows}
          environments={shownEnvironments}
          total={shownTotal}
          page={pages.page}
          go={pages.go}
          conflicted={conflicts.data?.total}
          search={search}
          setSearch={setSearch}
          idle={{
            environments: plainIdle,
            total: plainIdleTotal ?? lastIdle ?? 0,
            page: idlePage,
            go: (page) => setIdleAt({ q, page }),
          }}
        />
      </ListOrEmpty>
      {(github || byToken) && teamAdmin && <TeamRepositories team={workspaceId} />}
      {personal && <ConfigRepositories />}
      {(github ? personal || teamAdmin : byToken && personal) && <GitHubConnection />}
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
  /** Undefined while loading. */
  conflicted: number | undefined
  search: string
  setSearch: (value: string) => void
  /** Machines that don't sync config, folded below the rest. */
  idle: { environments: ConfigEnvironment[]; total: number; page: number; go: (page: number) => void }
}) {
  const { loading, environments, total, page, go, conflicted, search, setSearch, idle } = props
  const [showIdle, setShowIdle] = useShellState("config/config-sync.tsx:showIdle", false)
  return (
    <section className="flex flex-col gap-4">
      {/* The notice, at once where there was one the last time. */}
      <ListOrEmpty
        name="config-conflicts:{workspace}"
        isEmpty={conflicted === undefined ? undefined : conflicted > 0}
        empty={
          <div className="flex items-start gap-3 rounded-lg bg-surface p-4 text-sm">
            <WarningCircleIcon weight="fill" className="mt-0.5 size-4 shrink-0 text-warning" />
            <div className="flex min-w-0 flex-1 flex-col gap-0.5">
              <p className="font-medium">
                {conflicted === undefined || conflicted === 1
                  ? "Files on a machine changed in two places"
                  : `Files on ${conflicted} machines changed in two places`}
              </p>
              <p className="text-muted-foreground">
                These files changed on the machine and in the repository. Open the machine to choose which to keep.
              </p>
            </div>
          </div>
        }
      >
        {null}
      </ListOrEmpty>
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
          <TextButton
            className="inline-flex items-center gap-1.5 self-start text-sm text-muted-foreground"
            onClick={() => setShowIdle(!showIdle)}
          >
            <CaretRightIcon data-icon="inline-start" className={showIdle ? "rotate-90" : undefined} />
            Not syncing · {idle.total}
          </TextButton>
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
      <Table
        lastLine
        items={loading ? undefined : environments}
        rowKey={(environment) => environment.environment_id}
        placeholders={props.lastRows ?? 4}
        columns={[
          {
            header: "Machine",
            className: "md:w-[16%] xl:w-[20%]",
            bar: "w-28",
            cell: (environment) => {
              const state = syncState(environment)
              return (
                <WithDot
                  dot={
                    <HoverTip
                      label={state.label}
                      content={<StatusDot online={state.ok} warn={state.attention} bad={state.danger} />}
                    />
                  }
                >
                  <Link
                    href={`/machines/${encodeURIComponent(environment.machine_id)}/config`}
                    className="truncate-x min-w-0 font-medium trim-cap after:absolute after:inset-0"
                  >
                    {environment.alias}
                  </Link>
                </WithDot>
              )
            },
          },
          {
            header: "Repository",
            className: "hidden md:table-cell",
            bar: "w-40",
            cell: ({ repository_name: name }) => (
              <span className="block truncate" title={name}>
                {name}
              </span>
            ),
          },
          {
            header: "Direction",
            className: "hidden w-[15%] xl:table-cell xl:w-[14%]",
            bar: "w-20",
            cell: ({ mode = "" }) => (
              <span className="block truncate" title={directionLabels[mode]}>
                {directionLabels[mode]}
              </span>
            ),
          },
          {
            header: "Chosen by",
            className: "hidden w-[11%] xl:table-cell xl:w-[10%]",
            bar: "w-16",
            cell: ({ source = "" }) => sourceLabels[source],
          },
          {
            header: "Files",
            className: "hidden w-[6%] text-right sm:table-cell",
            cellClassName: "tabular-nums",
            bar: "w-6",
            cell: (environment) => environment.repository_name && environment.managed_path_count,
          },
          {
            header: "Status",
            className: "w-[45%] sm:w-[16%] xl:w-[15%]",
            // Most machines are in sync, which says nothing here.
            empty: true,
            cell: (environment) => {
              const state = syncState(environment)
              return (
                !["In sync", "Syncing", "Offline", "Off"].includes(state.label) && (
                  <span
                    className={`block truncate ${state.danger ? "text-destructive" : "text-muted-foreground"}`}
                    title={state.label}
                  >
                    {state.label}
                  </span>
                )
              )
            },
          },
          {
            header: "Last synced",
            className: "hidden w-32 sm:table-cell xl:w-[12%]",
            cellClassName: "whitespace-nowrap",
            bar: "w-20",
            cell: (environment) =>
              environment.last_successful_sync_at ? (
                <span className="relative z-10">
                  <Time iso={environment.last_successful_sync_at} relative />
                </span>
              ) : (
                // Only a machine that syncs can say it never has.
                environment.repository_name && "Never"
              ),
          },
        ]}
      />
      <ListPager page={page} size={cursorPageSize} total={total} go={go} />
    </>
  )
}

/** Whether a machine that was set up synced nothing. */
const offKey = "config-off:{machine}"

function TeamSyncRequestSection({ request }: { request: ConfigTeamSyncRequest }) {
  const queryClient = useQueryClient()
  // Also refreshes the bell's waitingConfigSyncQuery (keyed under ["config-sync", "team-requests"]).
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["config-sync"] })
  const answer = useMutation({
    mutationFn: (accept: boolean) => answerTeamSyncRequest(request, accept),
    onSuccess: refresh,
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) void refresh()
    },
  })
  const [replacing, setReplacing] = useState(false)
  const detail = teamRequestDetail(request)
  return (
    <Section title="Team request">
      <SettingRow
        stack
        label={
          <span className="block truncate" title="Your team wants to sync its config here">
            Your team wants to sync its config here
          </span>
        }
        description={
          <span className="block truncate" title={detail}>
            {detail}
          </span>
        }
      >
        <div className="flex gap-2">
          <Button variant="outline" disabled={answer.isPending} onClick={() => answer.mutate(false)}>
            Decline
          </Button>
          <Button
            disabled={answer.isPending}
            onClick={() => (replacesSync(request) ? setReplacing(true) : answer.mutate(true))}
          >
            Accept
          </Button>
        </div>
      </SettingRow>
      {replacing && replacesSync(request) && <AcceptTeamSync request={request} onClose={() => setReplacing(false)} />}
      {answer.isError && (
        <p className="border-b border-divider py-2 text-sm text-destructive">
          <ErrorMessage error={answer.error} />
        </p>
      )}
    </Section>
  )
}

function MachineSync({ environment, machine }: { environment: ConfigEnvironment; machine?: Machine }) {
  const workspace = useWorkspace()?.id ?? "personal"
  const source = environment.source
  const state = syncState(environment)
  const conflicts = environment.conflicts ?? []
  const review = environment.review ?? []
  const skipped = (environment.skipped ?? []).filter((path) => path.reason !== "repository_won")
  const replaced = (environment.skipped ?? []).filter((path) => path.reason === "repository_won")
  const ruleQuery = useQuery(configRuleQuery(environment.machine_id, workspace))
  const rule = ruleQuery.data
  const startsItself = Boolean(machine?.owner_team_id) && (ruleQuery.isPending || Boolean(rule?.start))
  const policyStarted = source === "team" && Boolean(rule?.start)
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
  // Nothing syncs on this machine ("Off"): the Start syncing form below needs no gray dot telling it so.
  const nothingSyncs = state.label === "Off"
  useLastCount(offKey, Number(nothingSyncs))
  return (
    <div className="flex flex-col gap-10">
      <KeptPart name="request">
        {environment.team_request ? <TeamSyncRequestSection request={environment.team_request} /> : null}
      </KeptPart>
      {(!nothingSyncs || detail || environment.team_failure || actions.length > 0) && (
        <div className="flex flex-col gap-1.5">
          {!nothingSyncs && (
            <WithDot
              capitals
              before
              dot={
                <StatusDot
                  online={state.ok}
                  warn={state.attention}
                  className={state.danger ? "bg-destructive" : undefined}
                />
              }
              className={`text-sm ${state.danger ? "text-destructive" : "text-muted-foreground"}`}
            >
              <>
                {state.label}
                {environment.last_successful_sync_at && (
                  <span className="text-muted-foreground">
                    · last synced <Time iso={environment.last_successful_sync_at} relative />
                  </span>
                )}
              </>
            </WithDot>
          )}
          {detail && <p className="text-sm">{detail}</p>}
          {environment.team_failure && (
            <p className="truncate text-sm" title={environment.team_failure}>
              {environment.team_failure}
            </p>
          )}
          {actions.length > 0 && <p className="text-sm text-muted-foreground">To fix: {actions.join("; ")}.</p>}
        </div>
      )}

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

      {/* A team's own machine starts by itself; a person's own can still be started after a "Decline". */}
      {machine && !environment.repository_name && !environment.team_request && !startsItself && (
        <section className="flex flex-col gap-3">
          <SectionHeading title="Start syncing" />
          <StartSync machine={machine} environment={environment} />
        </section>
      )}

      <KeptPart name="below" className="gap-10">
        <PolicyRule
          machineId={environment.machine_id}
          workspace={workspace}
          source={source}
          mine={mine}
          // Without a repository yet, Start syncing above already has the command.
          apply={environment.repository_name ? environment.alias : undefined}
        />

        <SyncActions
          environment={environment}
          machine={machine}
          policyStarted={policyStarted}
          rulePending={ruleQuery.isPending}
        />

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
        {replaced.length > 0 && (
          <PathList
            title="Replaced"
            paths={replaced}
            note="The repository's version won. The machine keeps its own version of each file here:"
            showDetail
          />
        )}
      </KeptPart>
    </div>
  )
}

/** The page of a machine that syncs, or of one that was set up and syncs nothing yet, as it was the last time. */
function MachineSyncSkeleton({ machine }: { machine?: Machine }) {
  const off = useLastCount(offKey, undefined) === 1
  return (
    <div className="flex flex-col gap-10">
      <KeptPart name="request" />
      {!off && <TextSkeleton className="w-48" />}
      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          {["Repository", "Chosen by", "Direction", "Files synced", "Updates", "Last synced", "Last attempt"].map(
            (label) => (
              <Detail key={label} label={label}>
                <TextSkeleton className="w-24" />
              </Detail>
            ),
          )}
        </dl>
      </section>
      {off && machine && (
        <section className="flex flex-col gap-3">
          <SectionHeading title="Start syncing" />
          <LoadingStartSync />
        </section>
      )}
      <KeptPart name="below" />
    </div>
  )
}

/** The policy rule that picks this machine's repository, when one matches. */
function PolicyRule(props: {
  machineId: string
  workspace: string
  source?: string
  mine: boolean
  /** The machine to apply on, where the page has no command for it yet. */
  apply?: string
}) {
  const { machineId, workspace, source, mine, apply } = props
  const [connecting, setConnecting] = useState(false)
  const { data: rule, isPending } = useQuery(configRuleQuery(machineId, workspace))
  if (isPending) return <KeptPart name="rule" />
  if (!rule?.matched) return <KeptPart name="rule">{null}</KeptPart>
  return (
    <KeptPart name="rule">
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
          <p className="text-sm text-muted-foreground">
            This machine uses its own choice, which comes before the rule.
          </p>
        )}
        {source === "recipe" && (
          <p className="text-sm text-muted-foreground">
            This machine uses its recipe’s repository, which comes before the rule.
          </p>
        )}
        {rule.state === "not_connected" && (
          <p className="text-sm text-muted-foreground">
            {rule.team_id
              ? "The team has this repository connected no more. An owner or admin connects it again, or changes the policy."
              : "This repository isn’t connected with this branch. Connect it, or change your policy."}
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
              This machine uses its own choice, which comes before the rule.
            </p>
            <Button variant="outline" size="lg" className="self-start" onClick={() => setConnecting(true)}>
              Connect a repository
            </Button>
            {connecting && (
              <ConnectDialog url={rule.repository_url} branch={rule.branch} onClose={() => setConnecting(false)} />
            )}
            {apply && <ApplyCommand machine={apply} />}
          </>
        )}
      </section>
    </KeptPart>
  )
}

function PathList({
  title,
  paths,
  note,
  command,
  showDetail,
}: {
  title: string
  paths: ConfigPath[]
  note?: string
  command?: string
  showDetail?: boolean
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
          <span
            className={showDetail ? "min-w-0 flex-1 break-all text-muted-foreground" : "shrink-0 text-muted-foreground"}
          >
            {showDetail ? path.detail : reasonLabel(path.reason)}
          </span>
        </div>
      ))}
    </Section>
  )
}
