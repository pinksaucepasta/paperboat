"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, apiAction, type Data, type Schemas } from "@/lib/api"
import { cursorPage } from "@/lib/cursor-pages"
import { queryKeys } from "@/lib/query-keys"

/*
 * Config sync keeps chosen files on each machine (dotfiles and the like) in a Git repository. The
 * machines report their state; the console shows it, and starts, changes and stops the sync. Conflicts are resolved on the
 * machine (`pb config conflict`), never here.
 */

/** One reported path: a conflict, a change waiting for approval, a skipped file, or one the repository replaced (detail says where the machine kept its own). */
export type ConfigPath = { path: string; bytes?: number; reason: string; detail?: string; revision?: string }

/** Team config sync request waiting for a machine's owner to accept or decline. */
export type ConfigTeamSyncRequest = Schemas["ConfigTeamSyncRequest"]

/** controlplane.ConfigAccountEnvironment: one machine's sync. */
export type ConfigEnvironment = {
  machine_id: string
  environment_id: string
  alias: string
  state: string
  mode?: "bidirectional" | "pull_only" | "push_only" | "disabled" | string
  repository_name?: string
  /** Who chose the repository: machine, tag_rule, recipe or team (sourceLabels). */
  source?: string
  repository_id?: string
  assignment_version?: number
  consent_state?: string
  remote_revision?: string
  adopted_team_id?: string
  team_request?: ConfigTeamSyncRequest
  team_failure?: string
  automatic_updates: boolean
  managed_path_count: number
  conflicts: ConfigPath[] | null
  review: ConfigPath[] | null
  skipped: ConfigPath[] | null
  error_code?: string
  recovery_actions: string[] | null
  last_successful_sync_at?: string
  last_attempt_at?: string
  updated_at?: string
}

/**
 * One page of a workspace's machines' sync, searched and filtered by the server (`machine` is one machine's row). A team
 * lists the machines on its repositories; Personal, your own that aren't.
 */
export const configStatusQuery = (options: {
  workspace: string
  q?: string
  state?: string
  machine?: string
  page?: number
}) =>
  queryOptions({
    queryKey: queryKeys.configStatus(options),
    queryFn: ({ signal }) =>
      cursorPage<ConfigEnvironment>(
        "config-sync/status",
        {
          workspace: options.workspace,
          ...(options.q && { q: options.q }),
          ...(options.state && { state: options.state }),
          ...(options.machine && { machine_id: options.machine }),
        },
        options.page ?? 1,
        signal,
      ),
    // Keep the last page while paging or searching, never to another workspace, machine or list (state).
    placeholderData: (previous, previousQuery) => {
      const before = previousQuery?.queryKey.at(-1) as typeof options | undefined
      return before?.workspace === options.workspace &&
        before.machine === options.machine &&
        before.state === options.state
        ? previous
        : undefined
    },
    refetchInterval: 15_000,
  })

export const directionLabels: Record<string, string> = {
  bidirectional: "Two-way",
  pull_only: "From the repository",
  push_only: "To the repository",
  disabled: "Off",
}

/** Why a path is listed (skipped, waiting for review, in conflict), in plain words; unknown codes say nothing. */
const reasons: Record<string, string> = {
  added: "New file",
  case_collision: "Name differs only in case",
  changed: "Changed",
  concurrent_update: "Changed while syncing",
  delete_modify: "Deleted on one side, changed on the other",
  max_batch_bytes: "Too much to sync at once",
  max_file_bytes: "Too large",
  merge_conflict: "Changed on both sides",
  mode_change: "Permissions differ",
  owned_by_other_user: "Belongs to another user",
  repository_won: "Replaced by the repository's version",
  source_changed: "Changed while syncing",
  type_change: "A link on one side",
  unsafe_permissions: "Permissions aren’t safe",
  unsupported_file_type: "Not a regular file",
  writable_by_other_users: "Other users can change it",
}
export const reasonLabel = (code: string): string | undefined => reasons[code]

/** What to do to recover, in plain words; unknown codes are left out. */
const actions: Record<string, string> = {
  apply_configuration: "apply the configuration again",
  check_repository_access: "check the repository's access",
  check_status: "check the status on the machine",
  choose_repository: "choose another repository",
  configure_repository_credentials: "connect the repository again",
  fix_configuration: "fix the configuration",
  fix_manifest: "fix the config manifest",
  fix_path_rules: "fix the path rules",
  keep_local: "keep the machine's version",
  keep_remote: "keep the repository's version",
  observe_remote: "wait for the repository to settle",
  reconnect_github: "reconnect GitHub",
  retry: "try again",
  review_revision: "review the change",
  wait_for_lease: "wait for the other machine to finish",
  wait_for_rollout: "wait for the update to finish",
}
export const actionLabels = (codes: string[]): string[] => codes.flatMap((code) => actions[code] ?? [])

/** A sync error in plain words; one this console doesn't know yet is a plain "Couldn’t sync". */
const errors: Record<string, string> = {
  access_decrypt_failed: "Couldn’t read the repository credentials",
  config_conflict: "Conflict",
  config_sync_failed: "Couldn’t sync",
  credential_expired: "Repository access expired",
  network_error: "Couldn’t reach the repository",
  provider_outcome_uncertain: "Couldn’t confirm the last sync",
  repository_not_allowed: "Repository not allowed",
  too_many_files: "Too many files: leave some out with exclude",
  repository_unreachable: "The repository is gone or GitHub no longer gives access",
}
const errorLabel = (code: string) => errors[code] ?? "Couldn’t sync"

const waitsForApproval = (code?: string) => code === "review_required" || code === "configuration_changed"

/** What the machine's page says about an error the policy or the team's connection causes, and who fixes it. */
export function errorDetail({
  error_code,
  adopted_team_id,
}: Pick<ConfigEnvironment, "error_code" | "adopted_team_id">) {
  if (error_code === "review_required")
    return "The repository has changes this machine takes only after approval: automatic updates are off."
  if (error_code === "configuration_changed")
    return "The config sync files changed. Run pb config sync apply on the machine to approve them."
  if (error_code === "repository_not_allowed")
    return "The team’s access policy does not let this machine use this repository. Run pb config sync apply on it."
  if (error_code === "repository_unreachable" && adopted_team_id)
    return "The team’s GitHub connection for this repository ended. An owner or admin connects it again."
}

/**
 * A machine's sync in a few words, whether it's fine, and whether it's a problem (conflicts,
 * errors) rather than something waiting for you. Conflicts and pending reviews come first.
 */
export function syncState(environment: ConfigEnvironment): {
  ok: boolean
  label: string
  attention: boolean
  danger: boolean
} {
  const conflicts = environment.conflicts?.length ?? 0
  const review = environment.review?.length ?? 0
  if (conflicts)
    return {
      ok: false,
      label: `${conflicts} ${conflicts === 1 ? "conflict" : "conflicts"}`,
      attention: true,
      danger: false,
    }
  if (review || waitsForApproval(environment.error_code))
    return { ok: false, label: "Waiting for approval", attention: true, danger: false }
  if (environment.team_request) return { ok: false, label: "Waiting for you", attention: true, danger: false }
  if (environment.team_failure) return { ok: false, label: "Couldn’t start", attention: true, danger: false }
  switch (environment.state) {
    case "healthy":
    case "watching":
      return { ok: true, label: "In sync", attention: false, danger: false }
    case "syncing":
    case "restoring":
    case "pending":
      return { ok: false, label: "Syncing", attention: false, danger: false }
    case "offline":
      return { ok: false, label: "Offline", attention: false, danger: false }
    case "disabled":
      return { ok: false, label: "Off", attention: false, danger: false }
    case "consent_required":
      return { ok: false, label: "Needs consent on the machine", attention: true, danger: false }
    case "revoked":
      return { ok: false, label: "Access revoked", attention: true, danger: true }
    case "warning":
      return { ok: false, label: "Warning", attention: true, danger: false }
    case "sync_uncertain":
      return { ok: false, label: "Couldn’t confirm the last sync", attention: true, danger: true }
    default:
      return {
        ok: false,
        label: environment.error_code ? errorLabel(environment.error_code) : "Couldn’t sync",
        attention: true,
        danger: true,
      }
  }
}

const json = { "content-type": "application/json" }
const post = <T>(path: string, body: unknown) =>
  api<T>(path, { method: "POST", headers: json, body: JSON.stringify(body) })
const machinePath = (machineId: string) => `machines/${encodeURIComponent(machineId)}/config-assignment`

/** What the person agrees to before a machine syncs; the sentence is the server's. */
export type ConfigWarning = Schemas["ConfigWarning"]

/** Says what a start, change or accepted request takes the place of; pb says it in the same words (configSyncReplaces). */
export function replacesText(
  machine: string,
  from: { name: string; branch: string },
  to: { name: string; branch?: string },
) {
  // The same name is another branch, or another team's connection.
  const same = from.name === to.name
  const old = same ? `${from.name} (${from.branch})` : from.name
  const next = same && to.branch ? `${to.name} (${to.branch})` : to.name
  return `${machine} now syncs from ${old}. It will sync from ${next} instead. Files already on it stay until the new repository changes them.`
}
export const configWarningQuery = (machineId: string) =>
  queryOptions({
    queryKey: ["config-sync", "warning", machineId] as const,
    queryFn: ({ signal }) => api<ConfigWarning>(`${machinePath(machineId)}/warning?workspace=personal`, { signal }),
  })

/** Names the chosen repository in the server's warning sentence when no assignment exists yet (or it is changing). */
export function warningText(text: string, repository?: string, currentRepository?: string) {
  if (!repository) return text
  const from = [currentRepository, "this repository"].find(
    (name) => name && text.startsWith(`Anyone who can open ${name} `),
  )
  return from ? `Anyone who can open ${repository} ${text.slice(`Anyone who can open ${from} `.length)}` : text
}

/** The fences (`assignment_version`, `warning_revision`, `remote_revision`) come from the machine's status row. */
export const acceptConfigConsent = (environment: ConfigEnvironment, warningRevision: string) =>
  post(`${machinePath(environment.machine_id)}/consent?workspace=personal`, {
    warning_revision: warningRevision,
    expected_version: environment.assignment_version,
  })
export const approveConfigRevision = (environment: ConfigEnvironment) =>
  post(`${machinePath(environment.machine_id)}/approve?workspace=personal`, {
    remote_revision: environment.remote_revision,
    expected_version: environment.assignment_version,
  })
/** Starts syncing, or changes the repository or direction; without a repository, the policy rule's. The machine must be online. */
export const startConfigSync = (
  machineId: string,
  body: { repository_id?: string; mode?: string; warning_revision: string; expected_version: number },
) => post(`${machinePath(machineId)}/start?workspace=personal`, body)
export const removeConfigConsent = (environment: ConfigEnvironment) =>
  apiAction(
    `${machinePath(environment.machine_id)}/consent?${new URLSearchParams({
      workspace: "personal",
      expected_version: String(environment.assignment_version),
    })}`,
    { method: "DELETE" },
  )

/** The repository line shown for a team's config sync request. */
export const teamRequestDetail = (request: Pick<ConfigTeamSyncRequest, "repository_name" | "branch" | "changed">) =>
  request.changed ? `${request.repository_name} · its paths changed` : `${request.repository_name} · ${request.branch}`

/** Accepts or declines a team's request to sync its config to your own machine. */
export const answerTeamSyncRequest = (
  request: Pick<ConfigTeamSyncRequest, "machine_id" | "repository_id">,
  accept: boolean,
) =>
  apiAction(`${machinePath(request.machine_id)}/team-request`, {
    method: "PUT",
    headers: json,
    body: JSON.stringify({ repository_id: request.repository_id, accept }),
  })

export type ForceAction = "force_pull" | "force_push"
export const forceWords: Record<ForceAction, string> = { force_pull: "FORCE PULL", force_push: "FORCE PUSH" }
/** Replaces the machine's files with the repository's (pull) or the repository's with the machine's (push). */
export const forceConfig = (environment: ConfigEnvironment, action: ForceAction) =>
  post(`config-sync/environments/${encodeURIComponent(environment.environment_id)}/force?workspace=personal`, {
    scope: "config",
    action,
    confirmation: forceWords[action],
    expected_remote_revision: environment.remote_revision,
    expected_assignment_version: environment.assignment_version,
  })

export type ConfigRepository = Schemas["ConfigRepository"]
export const configRepositoriesPageSize = 20
/** Your connected repositories; one a team's connection reads carries its `team_id`. */
export const configRepositoriesQuery = (page: number) =>
  queryOptions({
    queryKey: queryKeys.configRepositories(page),
    queryFn: ({ signal }) =>
      api<Data<"/v1/config-repositories">>(
        `config-repositories?${new URLSearchParams({
          workspace: "personal",
          limit: String(configRepositoriesPageSize),
          offset: String((page - 1) * configRepositoriesPageSize),
        })}`,
        { signal },
      ),
    placeholderData: (previous) => previous,
  })
/** Your repositories to choose from in one select. */
export const configRepositoryChoicesQuery = queryOptions({
  queryKey: ["config-sync", "repository-choices"] as const,
  queryFn: ({ signal }) =>
    api<Data<"/v1/config-repositories">>("config-repositories?workspace=personal&limit=100&offset=0", { signal }),
})
export type RepositoryCandidate = Schemas["ConfigRepositoryCandidate"]
/** One page of the GitHub repositories you could connect, by cursor (the list has no total). */
export const repositoryCandidatesQuery = (cursor: string) =>
  queryOptions({
    queryKey: ["config-sync", "candidates", cursor] as const,
    queryFn: ({ signal }) =>
      api<Data<"/v1/config-repositories/candidates">>(
        `config-repositories/candidates?${new URLSearchParams({ workspace: "personal", limit: "100", ...(cursor && { cursor }) })}`,
        { signal },
      ),
  })
export const connectRepository = (body: {
  provider: "github" | "git"
  external_ref: string
  display_name?: string
  branch: string
}) => post<ConfigRepository>("config-repositories?workspace=personal", body)
export const disconnectRepository = (id: string) =>
  apiAction(`config-repositories/${encodeURIComponent(id)}?workspace=personal`, { method: "DELETE" })

/** A repository the team connected: read through its GitHub connection, or by each machine at its address (git). */
export type TeamRepository = Schemas["TeamConfigRepository"]
const teamRepositories = (teamId: string) => `teams/${encodeURIComponent(teamId)}/config-repositories`
export const teamRepositoriesQuery = (teamId: string) =>
  queryOptions({
    queryKey: ["config-sync", "team-repositories", teamId] as const,
    queryFn: ({ signal }) => api<{ items: TeamRepository[] }>(teamRepositories(teamId), { signal }),
  })
/** Connects a repository by GitHub's id, or repairs an ended connection. */
export const connectTeamRepository = (teamId: string, repositoryId: string) =>
  apiAction(`${teamRepositories(teamId)}/${encodeURIComponent(repositoryId)}`, { method: "PUT" })
/**
 * Where a person who first has to connect their own GitHub account comes back to (`return_to`): it names the team's repository
 * the connect was for, and the person, so that nobody else signed in by then goes on with it.
 */
export const teamReconnectPath = (team: string, repository: string, person: string) =>
  `/config?${new URLSearchParams({ workspace: team, repository, person })}`
/** The team's repository a finished connect goes on with. `returnTo` is the server's answer, never this page's address. */
export function teamReconnect(returnTo?: string, person?: string) {
  const query = new URL(returnTo ?? "/", "http://console.invalid").searchParams
  const [team, repository] = [query.get("workspace"), query.get("repository")]
  return team && repository && person && query.get("person") === person ? { team, repository } : undefined
}
/** Goes on once, and only with a repository the team already has. A refusal is an answer: it is said with the name. */
export const teamReconnectQuery = (target: ReturnType<typeof teamReconnect>) =>
  queryOptions({
    queryKey: ["team-reconnect", target] as const,
    queryFn: async () => {
      if (!target) return null
      let name = "the team’s repository"
      try {
        const { items } = await api<{ items: TeamRepository[] }>(teamRepositories(target.team))
        const repository = items.find((each) => each.repository_id === target.repository)
        if (!repository) return null
        name = repository.display_name
        await connectTeamRepository(target.team, target.repository)
        return { name }
      } catch (error) {
        return { name, error: error as Error }
      }
    },
    enabled: Boolean(target),
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })
/** Connects a repository by its address; each machine reads it with its own credentials. */
export const connectTeamAddress = (
  teamId: string,
  { external_ref, display_name, branch }: Parameters<typeof connectRepository>[0],
) =>
  apiAction(`${teamRepositories(teamId)}/git`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({ external_ref, display_name, branch }),
  })
/** Connects the repository an access token reads (`GitHubStatus.team_token_url`), or gives a connected one a new token. */
export const connectTeamToken = (teamId: string, token: string, repositoryId?: string) =>
  apiAction(teamRepositories(teamId), {
    method: "POST",
    headers: json,
    body: JSON.stringify({ token, repository_id: repositoryId }),
  })
export const removeTeamRepository = (teamId: string, repositoryId: string) =>
  apiAction(`${teamRepositories(teamId)}/${encodeURIComponent(repositoryId)}`, { method: "DELETE" })

export const machinesStop = (count: number) =>
  count === 0
    ? "No machine syncs this repository yet."
    : `${count} ${count === 1 ? "machine stops" : "machines stop"} syncing this repository. Files already on them stay.`

/** The workspace policy `config_sync` rule that picks a machine's repository (none: nothing matched). */
export type ConfigMachineRule = Schemas["ConfigMachineRule"]
export const configRuleQuery = (machineId: string, workspace: string) =>
  queryOptions({
    queryKey: ["config-sync", "rule", machineId, workspace] as const,
    queryFn: ({ signal }) =>
      api<ConfigMachineRule>(
        `machines/${encodeURIComponent(machineId)}/config-rule?${new URLSearchParams({ workspace })}`,
        { signal },
      ),
    retry: false,
  })

/** Who chose a machine's repository (`source` of its config sync status row). */
export const sourceLabels: Record<string, string> = {
  machine: "This machine",
  tag_rule: "Policy rule",
  recipe: "Recipe",
  team: "Team",
}
