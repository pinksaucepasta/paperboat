"use client"

import { queryOptions } from "@tanstack/react-query"
import { queryKeys } from "@/lib/query-keys"
import { api, idempotencyKey, type Data, type Schemas } from "@/lib/api"
import { vaultCrypto } from "@/lib/envvault/crypto"
import { inboxBasename, uploadToInbox } from "@/lib/terminal/inbox-upload"
import type { InboxSend } from "@/lib/terminal/browser-terminal-wasm"
import { clean } from "@/lib/terminal/details"
import { machines, type MachineChannels } from "@/lib/terminal/machine-channel"
import { resourceId, type OperationOrResource, type Preview } from "@/lib/tunnels"

/*
 * Files: each machine's Paperboat Inbox (Downloads/Paperboat Inbox on the machine), where files
 * sent from the console, dropped into a terminal, sent with `pb send` or approved from a teammate
 * land. Paperboat neither keeps nor sees file names or contents: the machine answers every call live
 * over the page's end-to-end encrypted channel (lib/terminal/machine-channel.ts), so an offline machine's Inbox is
 * unavailable until it is back.
 */

export type InboxFile = { id: string; name: string; size: number; received_at: string }
/** A machine's Inbox right now, newest first (`total`; the list holds the newest 200). */
export type InboxListing = { total: number; items: InboxFile[] }

/** A Team Inbox request as `GET /v1/team-inbox/requests` lists it (teaminbox.Request). */
export type InboxRequest = Schemas["TeamInboxRequest"]

/** What a request row says about its files. */
export type RequestFiles = { title: string; more: number; encrypted: boolean }

/** A request's files, as the machine or vault that holds the key to their sealed list names them. */
export type NamedFile = { basename: string; size: number; sha256: string }

/**
 * The single place a request's files become words. Paperboat has only the number and size the sender declared; `opened`
 * is the list, and one that says something else is not shown as if it were that.
 */
export function displayRequestFiles(request: InboxRequest, opened?: NamedFile[]): RequestFiles {
  const count = request.file_count
  const counted = `${count} ${count === 1 ? "file" : "files"}`
  if (opened && !matches(request, opened)) return { title: `${counted} declared, but the file list differs`, more: 0, encrypted: false }
  if (opened?.[0]) return { title: opened[0].basename, more: opened.length - 1, encrypted: false }
  const title = request.stored ? (count > 1 ? `${count} encrypted files` : "Encrypted file") : counted
  return { title, more: 0, encrypted: request.stored }
}

/** Whether an opened list is the number of files and the size the sender declared. */
const matches = (request: InboxRequest, files: NamedFile[]) =>
  files.length === request.file_count && files.reduce((sum, file) => sum + file.size, 0) === request.total_bytes

type FileListGrant = Data<"/v1/team-inbox/files", "post">["grants"][number]

/**
 * The file names of live requests: this account's machine that receives (or sent) them opens each list and answers over
 * the page's encrypted channel. A request whose machine does not answer is left out.
 */
export async function liveNames(
  requests: InboxRequest[],
  workspace: string,
  steps: { grants: (ids: string[]) => Promise<FileListGrant[]>; request: MachineChannels["request"] } = {
    grants: async (request_ids) =>
      (
        await api<{ grants: FileListGrant[] }>("team-inbox/files", {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({ request_ids }),
        })
      ).grants,
    request: machines.request,
  },
): Promise<Record<string, NamedFile[]>> {
  const grants = await steps.grants(requests.map((request) => request.request_id))
  const answers = await Promise.all(
    grants.map((grant) =>
      steps
        .request<{ lists?: { request_id: string; files: NamedFile[] }[] }>(grant.machine_id, workspace, {
          action: "terminal-details",
          lists: grant.lists,
          grant: grant.credential,
        })
        // A machine names only the sends it was asked about.
        .then((answer) => answer.lists?.filter((one) => grant.lists?.some((list) => list.request_id === one.request_id)))
        .catch(() => undefined),
    ),
  )
  const named: Record<string, NamedFile[]> = {}
  for (const { request_id, files } of answers.flatMap((lists) => lists ?? [])) {
    if (requests.some((one) => one.request_id === request_id)) named[request_id] = files.map((file) => ({ ...file, basename: clean(file.basename, 255) }))
  }
  return named
}

let asked: InboxRequest[] = []
let answer: Promise<Record<string, NamedFile[]>> | undefined

/** One request's names (`null`: its machine did not answer). The rows of a list ask one by one and share one question. */
export function liveNamesOf(request: InboxRequest, workspace: string): Promise<NamedFile[] | null> {
  asked.push(request)
  answer ??= new Promise((resolve) => setTimeout(resolve)).then(() => {
    const requests = asked
    asked = []
    answer = undefined
    return liveNames(requests, workspace)
  })
  return answer.then((names) => names[request.request_id] ?? null)
}

/** `GET /v1/team-inbox/manifest-grants`: this account's grant per stored request (Km sealed to its ENV vault), with the
 * source machine identity key it is signed with. Byte fields are standard base64, as the Go worker reads them. */
type ManifestGrant = { request_id: string; sealed: string; writer_public: string }
type StoredManifest = { request_id: string; manifest_digest: string; sealed_manifest: string; grant: string; writer_public: string }

const storedNameSteps = {
  grants: async (ids: string[]) =>
    (await api<{ grants: ManifestGrant[] }>(`team-inbox/manifest-grants?${ids.map((id) => `request_id=${encodeURIComponent(id)}`).join("&")}`)).grants,
  open: async (manifests: StoredManifest[]) =>
    (await vaultCrypto<{ names: Record<string, NamedFile[]> }>({ action: "stored-names", stored_manifests: manifests })).names,
}

/**
 * The file names of stored requests, read in the unlocked ENV vault worker: it opens this account's grant (the
 * manifest key, never the content key), checks the source machine's signature and the digest, and decrypts the list.
 * A request without a grant is left out and stays encrypted.
 */
export async function storedNames(requests: InboxRequest[], steps = storedNameSteps): Promise<Record<string, NamedFile[]>> {
  const sealed = new Map(requests.filter((r) => r.stored && r.sealed_manifest).map((r) => [r.request_id, r]))
  if (sealed.size === 0) return {}
  const manifests = (await steps.grants([...sealed.keys()])).flatMap((grant) => {
    const request = sealed.get(grant.request_id)
    return request?.sealed_manifest
      ? [{ request_id: request.request_id, manifest_digest: request.manifest_digest, sealed_manifest: request.sealed_manifest, grant: grant.sealed, writer_public: grant.writer_public }]
      : []
  })
  if (manifests.length === 0) return {}
  const names = await steps.open(manifests)
  return Object.fromEntries(Object.entries(names).filter(([id]) => sealed.has(id)))
}

const filePath = (machineId: string, fileId: string) => `machines/${encodeURIComponent(machineId)}/inbox/${encodeURIComponent(fileId)}`

export const fileKeys = {
  /** Every machine's Inbox listing; refreshed after a send or delete. */
  inboxes: ["inbox"] as const,
  requests: queryKeys.inboxRequests,
}

const listInbox = (machineId: string, workspace: string) =>
  machines.request<InboxListing>(machineId, workspace, { action: "inbox-list" })

/** One machine's Inbox, read live from the machine, newest first. */
export const inboxQuery = (machineId: string, workspace: string) =>
  queryOptions({
    queryKey: [...fileKeys.inboxes, machineId],
    queryFn: () => listInbox(machineId, workspace),
    // The machine answers live, so poll gently and let a 409 machine_offline stand.
    refetchInterval: 30_000,
    retry: false,
  })

export const requestsQuery = (workspace: string) =>
  queryOptions({
    queryKey: fileKeys.requests(workspace),
    queryFn: async ({ signal }) =>
      (
        await api<Data<"/v1/team-inbox/requests">>(`team-inbox/requests?workspace=${encodeURIComponent(workspace)}`, {
          signal,
        })
      ).requests,
    // Often only while something moves; the bell looks for new ones once a minute too.
    refetchInterval: ({ state }) =>
      state.data?.some((one) => one.status === "approved" && !["done", "failed"].includes(one.transfer_state ?? "")) ? 30_000 : 60_000,
  })

const post = <T>(path: string, body?: unknown) =>
  api<T>(path, {
    method: "POST",
    headers: { "idempotency-key": idempotencyKey(), "content-type": "application/json" },
    body: JSON.stringify(body ?? {}),
  })

export const deleteInboxFile = (machineId: string, workspace: string, fileId: string) =>
  machines.request(machineId, workspace, { action: "inbox-delete", file_id: fileId })

/** Sends an Inbox file to one of the account's phones: the machine keeps a copy until the phone collects it. */
export const sendInboxFileToPhone = (machineId: string, fileId: string, appId: string, workspace: string) =>
  post<Data<"/v1/machines/{machine_id}/inbox/{file_id}/send", "post">>(
    `${filePath(machineId, fileId)}/send?${new URLSearchParams({ workspace })}`,
    { app_id: appId },
  )

/** Why the machine's own pb send did not arrive, by its error code. */
function inboxSendFailure(code: string | undefined, from: string, to: string) {
  switch (code) {
    case "authentication_required":
      return `${from} isn’t signed in to Paperboat as you, so it can’t send for you. Run pb login on it, then try again.`
    case "machine_offline":
      return `${to} is offline. Try again when it is back.`
    case "destination_storage_full":
    case "destination_cannot_store":
      return `${to} has no room for this file.`
    case "destination_file_system_limit":
    case "file_transfer_limit_exceeded":
      return `This file is too large to send to ${to}.`
    case "destination_busy":
      return `${to} is receiving too many files. Try again in a moment.`
    default:
      return `${from} couldn’t send the file. Run pb send there to see why.`
  }
}

/**
 * Has the machine that holds an Inbox file send it to another machine itself, as pb send there does. The browser only
 * starts it and asks how far it is: the machine finishes a send whose page was closed.
 */
export async function sendInboxFileToMachine(
  from: { id: string; alias: string },
  workspace: string,
  file: Pick<InboxFile, "id">,
  to: { id: string; label: string },
  onProgress: (fraction: number) => void,
  steps = { request: machines.request, wait: (ms: number) => new Promise((resolve) => setTimeout(resolve, ms)) },
) {
  const ask = { action: "inbox-send" as const, send_id: crypto.randomUUID(), file_id: file.id, machine_id: to.id }
  let answer = await steps.request<InboxSend>(from.id, workspace, ask)
  for (let lost = 0; answer.state === "sending"; ) {
    onProgress(answer.size ? answer.sent / answer.size : 0)
    await steps.wait(1000)
    try {
      answer = await steps.request<InboxSend>(from.id, workspace, ask)
      lost = 0
    } catch {
      if (++lost > 10) throw new Error(`The connection to ${from.alias} was lost. It goes on sending; look in ${to.label}’s Inbox.`)
    }
  }
  if (answer.state !== "sent") throw new Error(inboxSendFailure(answer.error, from.alias, to.label))
}

/** Serves an Inbox file at a preview link, as Share a file does, without uploading it again. */
export const shareInboxFile = async (
  machineId: string,
  fileId: string,
  input: { access: Preview["access_mode"]; hours: number; workspace: string },
) =>
  resourceId(
    await post<OperationOrResource>(`${filePath(machineId, fileId)}/share?${new URLSearchParams({ workspace: input.workspace })}`, {
      access_mode: input.access,
      expires_at: new Date(Date.now() + input.hours * 3_600_000).toISOString(),
    }),
  )

export const decideRequest = (request: InboxRequest, decision: "approve" | "decline") =>
  post(`team-inbox/requests/${encodeURIComponent(request.request_id)}/${decision}`, {
    expected_generation: request.decision_generation,
  })

/**
 * Shares a new file as a link without the server in the file's path: it goes into the machine's Inbox over
 * the terminal's encrypted connection (the same upload as Send files), then the Inbox file is shared like any
 * other. Answers the new preview's ID. `steps` are the three calls, so a test can stand in for them.
 */
export function shareNewFile(
  input: { machine: { id: string }; workspace: string; file: File; access: Preview["access_mode"]; hours: number },
  onProgress: (fraction: number) => void,
  steps = { upload: uploadToInbox, list: listInbox, share: shareInboxFile },
): { done: Promise<string>; cancel: () => void } {
  const upload = steps.upload(input.machine, input.workspace, [input.file], ({ transferredBytes, totalBytes }) =>
    onProgress(totalBytes ? transferredBytes / totalBytes : 0),
  )
  const done = upload.done.then(async ([receipt]) => {
    // The machine may have renamed it ("name (2).html") when the Inbox already held that name.
    const name = receipt ? inboxBasename(receipt) : input.file.name
    const item = (await steps.list(input.machine.id, input.workspace)).items.find((entry) => entry.name === name)
    if (!item) throw new Error(`${input.file.name} reached the machine but isn't in its Inbox yet. Share it from its row in a moment.`)
    return steps.share(input.machine.id, item.id, { access: input.access, hours: input.hours, workspace: input.workspace })
  })
  return { done, cancel: upload.cancel }
}

/** The machine a share dialog hosts on: the chosen one, else the first. A dialog opened from one machine's page is
 *  pinned to it, so a machine that cannot host leaves no destination rather than silently hosting on another. */
export function pickHost<T>(hosts: T[], isChosen: (host: T) => boolean, pinned: boolean): T | undefined {
  return hosts.find(isChosen) ?? (pinned ? undefined : hosts[0])
}
