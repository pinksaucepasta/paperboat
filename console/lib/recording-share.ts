"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, checked, send, unavailable, type Schemas } from "@/lib/api"
import { readAnswer, refusal } from "@/lib/request"
import type { ReplaySource } from "@/lib/recordings-replay"
import { recordingVault, type Recording } from "@/lib/recordings"

/*
 * Sharing one recording by link (shared/recording share.go). The link carries a random secret behind its "#", which a
 * browser never sends: it opens this recording's key and name and nothing else. The secret is made and opened in the
 * vault worker; the server stores it only sealed to the recording key.
 */

export type ShareState = Schemas["RecordingShareState"]
export type RecordingShare = Schemas["RecordingShare"]
export type SharedRecording = Schemas["SharedRecording"]
type Audience = RecordingShare["audience"]

const hour = 3_600
const day = 24 * hour
/** How long a link works, in seconds; 0 until it is stopped. */
export const shareTerms = [
  { value: hour, label: "In 1 hour" },
  { value: 8 * hour, label: "In 8 hours" },
  { value: day, label: "In 24 hours" },
  { value: 7 * day, label: "In 7 days" },
  { value: 30 * day, label: "In 30 days" },
  { value: 0, label: "Never" },
]

const path = (id: string) => `recordings/${encodeURIComponent(id)}/share`
const write = (method: string, body?: object): RequestInit => ({
  method,
  ...(body && { headers: { "content-type": "application/json" }, body: JSON.stringify(body) }),
})

export const shareQuery = (id: string) =>
  queryOptions({
    queryKey: ["recording-share", id],
    queryFn: ({ signal }) => api<ShareState>(path(id), { signal }),
    staleTime: 0,
  })

const vaultKeys = (id: string, state: ShareState) => ({
  team_id: state.team_id,
  recording_id: id,
  key_generation: state.key_generation,
  viewer_key: state.viewer_key,
  chain: state.chain,
})

/** The page of a share on this console, with its secret where no server sees it. */
export const shareLink = (share: string, secret: string) => `${window.location.origin}/r/${share}#${secret}`

/** Makes the link in the vault worker, then stores what the server keeps of it. The answer carries the secret only here. */
export async function createShare(
  id: string,
  state: ShareState,
  audience: Audience,
  emails: string[],
  seconds: number,
) {
  const { secret, ...sealed } = await recordingVault<{
    secret: string
    secret_sealed: string
    key_sealed: string
    name_sealed?: string
  }>({
    action: "recording-share-create",
    ...vaultKeys(id, state),
    key_sealed: state.key_sealed,
    name_sealed: state.name_sealed ?? "",
    command_sealed: state.command_sealed ?? "",
  })
  const share = await api<RecordingShare>(
    path(id),
    write("POST", {
      audience,
      ...(audience === "specific_emails" && { allowed_emails: emails }),
      ttl_seconds: seconds,
      ...sealed,
    }),
  )
  return { share, secret }
}

/** The link of a live share again, for anyone who holds the recording key. */
export async function openShareLink(id: string, state: ShareState, share: RecordingShare) {
  const { secret } = await recordingVault<{ secret: string }>({
    action: "recording-share-secret",
    ...vaultKeys(id, state),
    secret_sealed: share.secret_sealed,
  })
  return shareLink(share.id, secret)
}

export const updateShare = (id: string, change: Schemas["RecordingShareUpdate"]) =>
  api<RecordingShare>(path(id), write("PATCH", change))

export const stopShare = (id: string) => api<{ stopped: boolean }>(path(id), write("DELETE"))

/** Who opens a shared recording, in words for its list and its dialog. */
export const sharedWith: Record<Audience, string> = {
  public: "anyone with the link",
  specific_emails: "people you chose",
  team: "its team",
}

/** Why sharing with this audience is refused, in words. */
export const refusals = { policy: "Your policy doesn’t allow it.", plan: "On paid plans." }

/** What the page of a link shows before the recording itself. */
export type SharedAbout = Pick<Recording, "kind" | "started_at"> & { name?: string; ended_at: string }

/** The secret of the link in the address bar: 32 bytes as base64url. */
export const validSecret = (secret: string) => /^[A-Za-z0-9_-]{43}$/.test(secret)

/**
 * A visitor's read of a shared recording, signed in or not. A refusal is this page's own to explain, so unlike `api`
 * it never sends anyone to sign-in.
 */
async function openShare(share: string, how: Schemas["RecordingShareOpen"]): Promise<SharedRecording> {
  const at = `recording-shares/${encodeURIComponent(share)}/open`
  const response = await send(`/api/v1/${at}`, {
    ...write("POST", how),
    cache: "no-store",
  })
  const body = await readAnswer<SharedRecording>(response)
  if (!response.ok || !body?.data) throw refusal(response, body?.error, unavailable)
  return checked("POST", at, body.data, response)
}

/** Replays a shared recording with its link's secret; `onOpened` gets what the page shows of it as soon as it is known. */
export const sharedReplay = (
  share: string,
  secret: string,
  onOpened: (about: SharedAbout) => void,
): ReplaySource<SharedRecording> => ({
  request: (how) => openShare(share, how),
  open: async (answer) => {
    const { handle, name } = await recordingVault<{ handle: string; name: string }>({
      action: "recording-share-open",
      secret,
      recording_id: answer.recording_id,
      key_generation: answer.key_generation,
      key_sealed: answer.key_sealed,
      name_sealed: answer.name_sealed ?? "",
    })
    onOpened({ kind: answer.kind, started_at: answer.started_at, ended_at: answer.ended_at, name: name || undefined })
    return handle
  },
})
