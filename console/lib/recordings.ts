"use client"

import { keepPreviousData, queryOptions } from "@tanstack/react-query"
import { api, ApiError, type Me } from "@/lib/api"
import { vaultCrypto } from "@/lib/envvault/crypto"
import { parsePolicy } from "@/lib/policy"
import type { components } from "@/lib/api-schema"

// Session recordings (contract: shared/recording). Recordings stay on their machine, encrypted to a recording key
// (a team's, on the Team plan, or the person's own in their personal workspace, on every plan); the server lists them
// and hands each permitted viewer their sealed copy of that key.

type Schemas = components["schemas"]
export type Recording = Schemas["Recording"]
export type RecordingKeyState = Schemas["RecordingKeyState"]
export type RecordingViewer = Schemas["RecordingViewer"]
export type Replay = Schemas["RecordingReplay"]
type RecordingKey = Schemas["RecordingKey"]
type RecordingGrant = Schemas["RecordingGrant"]

export const recordingPageSize = 50

const team = (id: string) => `teams/${encodeURIComponent(id)}`
const json = { "content-type": "application/json" }

/** Server refusals worded for what the person can do next. */
export const recordingSentences: Record<string, string> = {
  team_plan_required: "This team needs the Team plan to record. Personal recordings are included on every plan.",
  recording_forbidden: "You can’t replay recordings on this machine. In a team, ask an admin for replay access.",
  recording_key_unavailable: "There is no recording key yet. It is created when the first recording starts.",
  recording_key_pending:
    "You can replay here, but nobody has given you a copy of the recording key yet. Ask a team member who can replay to open Recordings.",
  recording_key_conflict: "Something changed while you were here. Reload and try again.",
  recording_not_found: "This recording doesn’t exist or isn’t shared with you.",
  recording_deleted: "This recording was deleted from its machine.",
  machine_unavailable: "The recording’s machine is offline. Replay works again once it’s back online.",
  recording_unavailable: "Paperboat on the machine cannot record right now. Run pb doctor there.",
  recording_storage_failed:
    "The machine could not write the recording to its disk. Free some space there, then try again.",
  recording_policy_pending:
    "The machine has not picked up its recording settings yet. Check that it is online, then try again in a minute.",
  recording_off: "This team is suspended. Contact support.",
  recording_key_unverified:
    "The machine cannot verify the current recording key, so it does not record. If nobody replaced that key on purpose, treat it as a security problem.",
  recording_owner_only: "Only this machine’s owner can record it.",
  recording_active: "This terminal is already being recorded.",
  recording_inactive: "This terminal isn’t being recorded.",
  credential_expired: "The replay link expired. Open the recording again.",
}

/** A machine's refusal to start or stop a recording: the table above, but for the code replay words differently. */
export const recordingControlSentence = (code: string) =>
  code === "recording_forbidden"
    ? "Only a team owner or admin can do that on this machine. Ask one of them."
    : (recordingSentences[code] ?? code)

/** Refusals that may only mean the machine still waits for its workspace's first key (shared/recording SetupRefusal). */
const setupRefusals = new Set([
  "recording_key_unavailable",
  "recording_policy_pending",
  "team_plan_required",
  "recording_off",
])

/** The error's sentence from the table above, else its own message. */
export const recordingMessage = (error: unknown) =>
  (error instanceof ApiError && recordingSentences[error.code]) ||
  (error instanceof Error ? error.message : "Session recordings are unavailable. Try again.")

/** A load failure the table above words itself, as the refusal it is; it keeps the server's reference, which support searches for. */
export function recordingLoadError(error: Error | null): Error | null {
  if (!(error instanceof ApiError) || !recordingSentences[error.code]) return error
  return new ApiError(403, error.code, recordingSentences[error.code], undefined, undefined, {
    reference: error.reference,
    requestId: error.requestId,
  })
}

/** What a recording holds, as the list names it: a terminal session or a `pb exec` run. */
export const recordingKinds: Record<Recording["kind"], string> = { terminal: "Terminal", exec: "Command" }

/** What the list's filter shows: one kind, or the deleted ones, which are left out otherwise. */
export const recordingFilters = { terminal: "Terminals", exec: "Commands", deleted: "Deleted" }
export type RecordingFilter = keyof typeof recordingFilters

/** How often the recordings list refreshes: 3 s while one is actively recording, else 15 s. */
export const recordingsPoll = (recordings: Pick<Recording, "state">[] | undefined) =>
  recordings?.some((recording) => recording.state === "recording") ? 3_000 : 15_000

export const recordingsQuery = (teamId: string, machine: string | undefined, page: number, filter?: RecordingFilter) =>
  queryOptions({
    queryKey: ["recordings", teamId, machine ?? "", page, filter ?? ""],
    queryFn: ({ signal }) => {
      const params = new URLSearchParams({
        limit: String(recordingPageSize),
        offset: String((page - 1) * recordingPageSize),
        ...(machine && { machine }),
        ...(filter === "deleted" ? { deleted: "true" } : filter && { kind: filter }),
      })
      return api<Schemas["RecordingList"]>(`${team(teamId)}/recordings?${params}`, { signal })
    },
    enabled: Boolean(teamId),
    placeholderData: keepPreviousData,
    refetchInterval: (query) => recordingsPoll(query.state.data?.recordings),
    retry: (count, error) => !(error instanceof ApiError && error.status >= 400 && error.status < 500) && count < 2,
  })

/** The workspace id the recording routes take: a team's id, or "personal". */
export const personalWorkspace = "personal"

/**
 * Whose recording key a machine records with (server recordings MachinePolicy, paperboat.recording_team): its owning
 * team's; on your own personal machine shared into a team, that team's (recording_team_id); on your own unshared
 * personal machine, your personal one. Undefined for anyone else's personal machine: its owner's key is theirs alone,
 * and a shared machine's team is named only to its owner (a team admin makes that key from Recordings settings).
 */
export function recordingWorkspaceFor(
  machine: Pick<components["schemas"]["Machine"], "owner_team_id" | "owner_account" | "recording_team_id"> | undefined,
  me: string | undefined,
): string | undefined {
  if (machine?.owner_team_id) return machine.owner_team_id
  if (!machine || !me || machine.owner_account !== me) return undefined
  return machine.recording_team_id || personalWorkspace
}

/**
 * What the recording key is sealed under (shared/recording PersonalScope): the team id, or "personal:<account>" in
 * the personal workspace, whose only viewer is its owner.
 */
export const recordingScope = (workspaceId: string, viewers: { account_id: string }[]) =>
  workspaceId === personalWorkspace && viewers[0] ? `${personalWorkspace}:${viewers[0].account_id}` : workspaceId

export const recordingKeyQuery = (teamId: string) =>
  queryOptions({
    queryKey: ["recordings", teamId, "key"],
    queryFn: ({ signal }) => api<RecordingKeyState>(`${team(teamId)}/recording-key`, { signal }),
    enabled: Boolean(teamId),
    retry: (count, error) => !(error instanceof ApiError && error.status >= 400 && error.status < 500) && count < 2,
  })

// The server's JSON carries bytes as standard base64 (Go encoding/json); the vault worker speaks base64url.
const byteFields = new Set([
  "sharing_public_key",
  "sealed",
  "name_sealed",
  "command_sealed",
  "key_sealed",
  "secret_sealed",
  "share_name_sealed",
  "sealed_previous",
  "public_key",
  "signing_public_key",
  "rotation_signature",
  "reset_public_key",
  "reset_signature",
  "file",
])

/** Rewrites every byte field (by name, at any depth) between standard base64 and unpadded base64url. */
export function convertBytes<T>(value: T, to: "url" | "std"): T {
  const convert = (text: string) =>
    to === "url"
      ? text.replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "")
      : text
          .replace(/-/g, "+")
          .replace(/_/g, "/")
          .padEnd(Math.ceil(text.length / 4) * 4, "=")
  const walk = (item: unknown, key?: string): unknown =>
    Array.isArray(item)
      ? item.map((entry) => walk(entry))
      : item && typeof item === "object"
        ? Object.fromEntries(Object.entries(item).map(([name, entry]) => [name, walk(entry, name)]))
        : typeof item === "string" && key && byteFields.has(key)
          ? convert(item)
          : item
  return walk(value) as T
}

type VaultRequest = { action: string } & Record<string, unknown>

/** What the vault WASM receives for a recording call: one JSON request, its byte fields in base64url. */
export const recordingVaultRequest = (request: VaultRequest) => convertBytes(request, "url")

/** One recording call to the vault worker, with byte fields converted both ways. */
export async function recordingVault<T>(request: VaultRequest): Promise<T> {
  return convertBytes(await vaultCrypto<T>(recordingVaultRequest(request)), "std")
}

/** The key fields of a list or a replay answer that open its recordings' sealed names (absent: no key copy held). */
export type RecordingKeys = Pick<Schemas["RecordingList"], "team_id" | "viewer_key" | "chain">
export type SealedNames = Pick<Recording, "id" | "kind" | "key_generation" | "name_sealed" | "command_sealed">
/** name: what it is called. command: what ran, an exec's command line or a terminal's window title. */
export type RecordingNames = { name?: string; command?: string }

const nameKeys = (recording: Pick<Recording, "id" | "key_generation">, keys: RecordingKeys) => ({
  team_id: keys.team_id,
  recording_id: recording.id,
  key_generation: recording.key_generation,
  viewer_key: keys.viewer_key,
  chain: keys.chain ?? [],
})

/**
 * A recording's name and what ran in it, opened in the vault worker (both are end-to-end encrypted to the recording
 * key) with the list's or the replay's key copy and chain.
 */
export const openRecordingNames = (recording: SealedNames, keys: RecordingKeys) =>
  recordingVault<RecordingNames>({
    action: "recording-names-open",
    ...nameKeys(recording, keys),
    name_sealed: recording.name_sealed ?? "",
    command_sealed: recording.command_sealed ?? "",
  })

/**
 * Renames a recording: the vault worker seals the name, so the server only ever holds it encrypted. A shared one's page
 * shows its name under the link's own key, so it is sealed for that too.
 */
export async function renameRecording(
  recording: Pick<Recording, "id" | "key_generation">,
  keys: RecordingKeys,
  name: string,
) {
  const share = await api<Schemas["RecordingShareState"]>(`recordings/${encodeURIComponent(recording.id)}/share`).then(
    (state) => state.share,
    (error: unknown) => {
      if (error instanceof ApiError && error.status === 409) return null // it cannot be shared: running, or without a key
      throw error
    },
  )
  const sealed = await recordingVault<{ name_sealed: string; share_name_sealed?: string }>({
    action: "recording-name-seal",
    ...nameKeys(recording, keys),
    name,
    secret_sealed: share?.secret_sealed ?? "",
  })
  await api(`recordings/${encodeURIComponent(recording.id)}/name`, {
    method: "PUT",
    headers: json,
    body: JSON.stringify(sealed),
  })
}

/** The bound on a name (cli/internal/recording MaxName, bytes) and its one line, checked again where it is sealed. */
export function recordingNameProblem(name: string) {
  if (!name) return "Enter a name."
  if (new TextEncoder().encode(name).length > 256) return "Use a shorter name."
}

/** What names a recording and, when that is its name, what ran in it. Undefined while its names are not open. */
export function recordingTitle(names: RecordingNames | undefined): { title?: string; ran?: string } {
  const { name, command } = names ?? {}
  return name ? { title: name, ran: command } : { title: command }
}

/** Viewers a copy can be sealed for: they have a vault, and no copy of the current generation yet. */
export const waitingViewers = (state: RecordingKeyState) =>
  state.viewers.filter(
    (viewer): viewer is Required<RecordingViewer> => Boolean(viewer.sharing_public_key) && !viewer.has_grant,
  )

/**
 * Generation 1: the vault worker makes the key pair, seals its private half to every viewer that has a vault and
 * forgets it; only the public half and the sealed copies reach the server.
 */
export async function createRecordingKey(teamId: string, viewers: Required<RecordingViewer>[]) {
  const made = await recordingVault<{ key: RecordingKey; grants: RecordingGrant[] }>({
    action: "recording-key-create",
    team_id: recordingScope(teamId, viewers),
    viewers: viewers.map(({ account_id, sharing_public_key }) => ({ account_id, sharing_public_key })),
  })
  return api<RecordingKey>(`${team(teamId)}/recording-key`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({ key: made.key, grants: made.grants }),
  })
}

export const recordingNeedsEnv =
  "Recordings are end-to-end encrypted. Choose an environment password first, then start the recording again."

/** Of a team: the password would have to be a viewer's, and this person is none. */
export const recordingNeedsViewerEnv =
  "Nobody who may replay this team’s recordings has an environment password yet. One of them chooses it under Environment."

/** A team's key is made for the people who may replay; with no replay rule there is nobody to make it for. */
export const recordingNeedsViewer =
  "Nobody on this team can replay recordings yet. Allow replay first, then start the recording again."

/** Making a team's first key needs a team owner or admin (security settings); a member's start cannot. */
export const recordingNeedsAdmin =
  "This machine’s team has no recording key yet. A team owner or admin creates it by recording once."

/**
 * Generation 1 is made when the first recording needs it, never by a separate step. Two browsers at once: the server keeps one generation 1 and refuses the
 * other (recording_key_conflict), which goes on with the winner's key.
 */
export async function ensureRecordingKey(teamId: string): Promise<void> {
  const state = await api<RecordingKeyState>(`${team(teamId)}/recording-key`)
  if (state.key) return
  if (!state.can_create) throw new Error(recordingNeedsAdmin)
  if (state.viewers.length === 0) throw new Error(recordingNeedsViewer)
  const sealable = state.viewers.filter((viewer): viewer is Required<RecordingViewer> =>
    Boolean(viewer.sharing_public_key),
  )
  if (sealable.length === 0) {
    const me = await api<Me>("me")
    throw new Error(
      state.viewers.some((viewer) => viewer.account_id === me.id) ? recordingNeedsEnv : recordingNeedsViewerEnv,
    )
  }
  try {
    await createRecordingKey(teamId, sealable)
  } catch (error) {
    if (!(error instanceof ApiError && error.code === "recording_key_conflict")) throw error
  }
}

/** Asked to record what is already recorded (another window, a rule): that is what was wanted. */
const started = (code: string | undefined) => (code === "recording_active" ? undefined : code)

/**
 * Starts a recording. A workspace with no recording key gets generation 1 here first (ensureRecordingKey), then the
 * start is retried while the machine picks the new key up from its policy (the server publishes it at once). Resolves
 * the refusal code, or nothing when the machine started it; rejects when the key cannot be made (recordingNeedsViewer, recordingNeedsEnv).
 */
export async function startRecording(
  control: (action: "record-start") => Promise<string | undefined>,
  teamId: string | undefined,
  ensure: (teamId: string) => Promise<void> = ensureRecordingKey,
): Promise<string | undefined> {
  const code = await control("record-start")
  if (!code || !setupRefusals.has(code)) return started(code)
  if (!teamId) {
    if (code === "recording_key_unavailable") throw new Error(recordingNeedsAdmin)
    return code
  }
  try {
    await ensure(teamId)
  } catch (error) {
    // A plain member's machine shared into a team: the server refuses them the team's first key (recording_forbidden),
    // whose own sentence is about replay access.
    if (error instanceof ApiError && error.code === "recording_forbidden") throw new Error(recordingNeedsAdmin)
    // A suspended team's key cannot be read: the machine's own refusal says it best, not "this recording doesn't exist".
    if (error instanceof ApiError && error.code === "recording_not_found") return code
    throw error
  }
  for (let attempt = 0; attempt < 40; attempt++) {
    await new Promise((resolve) => setTimeout(resolve, 250))
    const retried = await control("record-start")
    if (!retried || !setupRefusals.has(retried)) return started(retried)
  }
  return "recording_policy_pending" // the server has the key and allows recording: only the machine is behind
}

/** Seals the caller's own copy (opened in the unlocked vault) for the viewers still waiting. */
export async function grantRecordingKey(teamId: string, state: RecordingKeyState) {
  if (!state.key || !state.my_key) throw new Error(recordingSentences.recording_key_pending)
  const viewers = waitingViewers(state)
  const sealed = await recordingVault<{ grants: RecordingGrant[] }>({
    action: "recording-key-grant",
    team_id: recordingScope(teamId, state.viewers),
    generation: state.my_key.generation,
    sealed: state.my_key.sealed,
    viewers: viewers.map(({ account_id, sharing_public_key }) => ({ account_id, sharing_public_key })),
  })
  return api<Schemas["RecordingGrantsResult"]>(`${team(teamId)}/recording-key/grants`, {
    method: "PUT",
    headers: json,
    body: JSON.stringify({ generation: state.key.generation, grants: sealed.grants }),
  })
}

/**
 * Replaces the recording key (generation N+1) from a member's own copy of generation N: the vault worker opens the copy,
 * makes the new key pair, signs it with generation N's signing key, seals the old bundle to the new key (older
 * recordings stay readable) and the new one to every viewer with a vault. Machines accept the new key only because
 * that signature verifies under the key they pinned. Only public keys, the signature and sealed copies reach the server.
 */
export async function rotateRecordingKey(
  teamId: string,
  state: RecordingKeyState,
  vault: typeof recordingVault = recordingVault,
) {
  if (!state.key || !state.my_key) throw new Error(recordingSentences.recording_key_pending)
  // A copy of an older generation cannot sign the next one.
  if (state.my_key.generation !== state.key.generation)
    throw new ApiError(409, "recording_key_conflict", recordingSentences.recording_key_conflict)
  const viewers = state.viewers.filter((viewer): viewer is Required<RecordingViewer> =>
    Boolean(viewer.sharing_public_key),
  )
  if (viewers.length === 0) throw new Error(recordingSentences.recording_key_conflict)
  const made = await vault<{ key: RecordingKey; sealed_previous: string; grants: RecordingGrant[] }>({
    action: "recording-key-rotate",
    team_id: recordingScope(teamId, state.viewers),
    generation: state.my_key.generation,
    sealed: state.my_key.sealed,
    reset_public_key: state.key.reset_public_key,
    viewers: viewers.map(({ account_id, sharing_public_key }) => ({ account_id, sharing_public_key })),
  })
  return api<RecordingKey>(`${team(teamId)}/recording-key`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({ key: made.key, sealed_previous: made.sealed_previous, grants: made.grants }),
  })
}

/** Nobody holds the key: no viewer has a copy of the current generation. */
export const keyHeld = (state: RecordingKeyState) => state.viewers.some((viewer) => viewer.has_grant)

/**
 * Resets a recording key nobody holds (team owner only): the vault worker signs the next generation with this account's
 * ENV writer key, the identity the ENV team-vault reset uses, and seals it for every viewer with a vault. Machines accept
 * it only because that signature verifies under the reset key generation 1 pinned. There is no previous bundle, so every
 * recording made before becomes unreadable. Only public keys, the signature and sealed copies reach the server.
 */
export async function resetRecordingKey(
  teamId: string,
  state: RecordingKeyState,
  vault: typeof recordingVault = recordingVault,
) {
  if (!state.key?.reset_public_key)
    throw new ApiError(409, "recording_key_conflict", recordingSentences.recording_key_conflict)
  const viewers = state.viewers.filter((viewer): viewer is Required<RecordingViewer> =>
    Boolean(viewer.sharing_public_key),
  )
  if (viewers.length === 0) throw new Error(recordingSentences.recording_key_conflict)
  const made = await vault<{ key: RecordingKey; grants: RecordingGrant[] }>({
    action: "recording-key-reset",
    team_id: recordingScope(teamId, state.viewers),
    generation: state.key.generation,
    reset_public_key: state.key.reset_public_key,
    viewers: viewers.map(({ account_id, sharing_public_key }) => ({ account_id, sharing_public_key })),
  })
  return api<RecordingKey>(`${team(teamId)}/recording-key`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({ key: made.key, grants: made.grants }),
  })
}

/** Whether a saved policy has a rule that records sessions, so it needs the recording key. */
export const recordsSessions = (text: string) =>
  Boolean(parsePolicy(text)?.rules?.some((rule) => rule.allow?.includes("record")))

// ---- Asciicast v2 (what a recording decrypts to) ----

export type CastEvent = { time: number; code: "o" | "r" | "m"; data: string }
/** exec: the header's run details for a `pb exec` recording (kind "exec"); argv is joined with spaces for display. */
export type Cast = {
  width: number
  height: number
  started: number
  events: CastEvent[]
  duration: number
  exec?: { command: string; runAs?: string }
}

/** Parses asciicast v2 lines; unknown event codes and blank lines are skipped, a bad line throws. */
export function parseCast(text: string): Cast {
  const lines = text.split("\n").filter((line) => line.trim())
  const header = JSON.parse(lines[0] ?? "null") as {
    version?: number
    width?: number
    height?: number
    timestamp?: number
    paperboat?: { kind?: unknown; argv?: unknown; run_as?: unknown }
  } | null
  if (!header || header.version !== 2 || !(Number(header.width) > 0) || !(Number(header.height) > 0))
    throw new Error("The recording’s header is invalid.")
  const events: CastEvent[] = []
  for (const line of lines.slice(1)) {
    const [time, code, data] = JSON.parse(line) as [number, string, string]
    if (typeof time !== "number" || typeof data !== "string") throw new Error("The recording has an invalid event.")
    if (code === "o" || code === "r" || code === "m") events.push({ time, code, data })
  }
  return {
    width: Number(header.width),
    height: Number(header.height),
    started: Number(header.timestamp ?? 0) * 1000,
    events,
    duration: events.at(-1)?.time ?? 0,
    ...(execInfo(header.paperboat) && { exec: execInfo(header.paperboat) }),
  }
}

function execInfo(info?: { kind?: unknown; argv?: unknown; run_as?: unknown }) {
  if (info?.kind !== "exec" || !Array.isArray(info.argv) || !info.argv.every((arg) => typeof arg === "string"))
    return undefined
  return { command: info.argv.join(" "), ...(typeof info.run_as === "string" && info.run_as && { runAs: info.run_as }) }
}

/** "1h 02m", "4m 05s", "12s". */
export function formatDuration(seconds: number) {
  const s = Math.max(0, Math.round(seconds))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  if (h) return `${h}h ${String(m).padStart(2, "0")}m`
  if (m) return `${m}m ${String(s % 60).padStart(2, "0")}s`
  return `${s}s`
}

/** "1:02:05" or "4:05" for the player's clock. */
export function formatClock(seconds: number) {
  const s = Math.max(0, Math.floor(seconds))
  const h = Math.floor(s / 3600)
  const mm = String(Math.floor((s % 3600) / 60)).padStart(h ? 2 : 1, "0")
  return `${h ? `${h}:` : ""}${mm}:${String(s % 60).padStart(2, "0")}`
}

/** The longest pause a replay shows, in seconds (`pb recordings play --idle-limit` has the same default). */
const longestPause = 2

/** Where the clock goes when pauses are skipped: to the next event, once `longestPause` passed since the last one. */
export function skipPause(events: CastEvent[], next: number, clock: number) {
  const last = events[next - 1]?.time ?? 0
  return next < events.length && clock - last >= longestPause ? Math.max(clock, events[next].time) : clock
}

export type PlayerKey = { toggle: true } | { move: number } | { faster: boolean }

/** What a key does in the player; nothing while typing, in a dialog or menu, or where the key has its own use. */
export function playerKey(event: KeyboardEvent): PlayerKey | undefined {
  if (event.ctrlKey || event.metaKey || event.altKey) return
  const on = (where: string) => Boolean((event.target as Element | null)?.closest?.(where))
  if (on('[role="dialog"], [role="alertdialog"], [role="menu"]')) return
  // The picture is not a place to type, although the terminal has a text field there and calls itself a group.
  const picture = on(".terminal-host")
  if (on('input:not([type="range"]), textarea, [contenteditable]') && !picture) return
  if (event.key === " " && !event.repeat && !on("button, a")) return { toggle: true }
  if ((event.key === "ArrowLeft" || event.key === "ArrowRight") && (picture || !on('[role="group"], [role="toolbar"]')))
    return { move: event.key === "ArrowLeft" ? -5 : 5 }
  if (event.key === "<" || event.key === ">") return { faster: event.key === ">" }
}

/**
 * The player's "position / total". The total rounds up, so a recording of a few keystrokes (under a second) never reads
 * 0:00; at the end the position shows the total.
 */
export function playerClock(time: number, duration: number) {
  const total = Math.ceil(duration)
  return `${duration > 0 && time >= duration ? formatClock(total) : formatClock(time)} / ${formatClock(total)}`
}

/**
 * Reassembles the replay stream: binary frames whose start is their byte offset, carrying segment files each behind a
 * 4-byte big-endian length. Returns the segment files completed by each frame, in order.
 */
export class SegmentFramer {
  private buffer = new Uint8Array(0)
  private offset = 0

  push(start: number, data: Uint8Array): Uint8Array[] {
    if (start !== this.offset) throw new Error("The recording stream skipped or repeated bytes.")
    this.offset += data.byteLength
    const joined = new Uint8Array(this.buffer.byteLength + data.byteLength)
    joined.set(this.buffer)
    joined.set(data, this.buffer.byteLength)
    const files: Uint8Array[] = []
    let at = 0
    while (joined.byteLength - at >= 4) {
      const size = new DataView(joined.buffer, at, 4).getUint32(0)
      if (size === 0 || size > maxSegmentFile) throw new Error("The recording stream has an invalid segment.")
      if (joined.byteLength - at - 4 < size) break
      files.push(joined.slice(at + 4, at + 4 + size))
      at += 4 + size
    }
    this.buffer = joined.slice(at)
    return files
  }

  /** Whether a partial segment is still waiting for bytes. */
  get pending() {
    return this.buffer.byteLength > 0
  }
}

/** cli/internal/recording MaxSegmentFile: 4 MiB of asciicast plus 64 KiB. */
const maxSegmentFile = (4 << 20) + (64 << 10)

/** Bytes as standard base64 (a segment file for the vault; recordingVault converts it). */
export function toBase64(bytes: Uint8Array) {
  let text = ""
  for (let i = 0; i < bytes.length; i += 0x8000) text += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  return btoa(text)
}
