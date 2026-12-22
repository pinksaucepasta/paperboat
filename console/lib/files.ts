"use client"

import { queryOptions } from "@tanstack/react-query"
import { queryKeys } from "@/lib/query-keys"
import { api, idempotencyKey, type Data, type Schemas } from "@/lib/api"
import { vaultCrypto } from "@/lib/envvault/crypto"
import { inboxDownload } from "@/lib/inbox-download"
import { inboxBasename, uploadToInbox } from "@/lib/terminal/inbox-upload"
import { machines } from "@/lib/terminal/machine-channel"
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
export type RequestFiles = { title: string; more: number; totalBytes: number; encrypted: boolean }

/**
 * The single place a request's files become words. Stored requests carry no plaintext names, so they read
 * "Encrypted file(s)"; the unlock phase returns the decrypted names here instead.
 */
export function displayRequestFiles(request: InboxRequest, opened?: InboxRequest["files"]): RequestFiles {
  const files = request.files?.length ? request.files : (opened ?? [])
  const [first, ...rest] = files
  if (first) return { title: first.basename, more: rest.length, totalBytes: files.reduce((sum, f) => sum + f.size, 0), encrypted: false }
  const count = request.file_count ?? 1
  const title = count > 1 ? `${count} encrypted files` : "Encrypted file"
  return { title, more: 0, totalBytes: request.total_bytes ?? 0, encrypted: true }
}

/** `GET /v1/team-inbox/manifest-grants`: this account's grant per stored request (Km sealed to its ENV vault), with the
 * source machine identity key it is signed with. Byte fields are standard base64, as the Go worker reads them. */
type ManifestGrant = { request_id: string; sealed: string; writer_public: string }
type StoredManifest = { request_id: string; manifest_digest: string; sealed_manifest: string; grant: string; writer_public: string }

const storedNameSteps = {
  grants: async (ids: string[]) =>
    (await api<{ grants: ManifestGrant[] }>(`team-inbox/manifest-grants?${ids.map((id) => `request_id=${encodeURIComponent(id)}`).join("&")}`)).grants,
  open: async (manifests: StoredManifest[]) =>
    (await vaultCrypto<{ names: Record<string, InboxRequest["files"]> }>({ action: "stored-names", stored_manifests: manifests })).names,
}

/**
 * The file names of stored requests, read in the unlocked ENV vault worker: it opens this account's grant (the
 * manifest key, never the content key), checks the source machine's signature and the digest, and decrypts the list.
 * A request without a grant, or whose list does not match the server's count and size, is left out and stays encrypted.
 */
export async function storedNames(requests: InboxRequest[], steps = storedNameSteps): Promise<Record<string, InboxRequest["files"]>> {
  const sealed = new Map(requests.filter((r) => r.sealed_manifest && !r.files?.length).map((r) => [r.request_id, r]))
  if (sealed.size === 0) return {}
  const manifests = (await steps.grants([...sealed.keys()])).flatMap((grant) => {
    const request = sealed.get(grant.request_id)
    return request?.sealed_manifest
      ? [{ request_id: request.request_id, manifest_digest: request.manifest_digest, sealed_manifest: request.sealed_manifest, grant: grant.sealed, writer_public: grant.writer_public }]
      : []
  })
  if (manifests.length === 0) return {}
  const names = await steps.open(manifests)
  return Object.fromEntries(
    Object.entries(names).filter(([id, files]) => {
      const request = sealed.get(id)
      return request && files.length === request.file_count && files.reduce((sum, f) => sum + f.size, 0) === request.total_bytes
    }),
  )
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
    refetchInterval: 30_000,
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
export const sendInboxFileToApp = (machineId: string, fileId: string, appId: string, workspace: string) =>
  post<Data<"/v1/machines/{machine_id}/inbox/{file_id}/send", "post">>(
    `${filePath(machineId, fileId)}/send?${new URLSearchParams({ workspace })}`,
    { app_id: appId },
  )

/** An Inbox file read into this browser, to send on to another machine; `discard` it once it is sent. */
export function readInboxFile(machine: { id: string; alias: string }, workspace: string, file: InboxFile) {
  const download = inboxDownload({ machineId: machine.id, workspace, file }, () => undefined)
  return {
    file: download.run().then(
      ({ blob }) => new File([blob], file.name),
      (error: Error) => {
        throw error.name === "AbortError"
          ? new Error("Canceled.")
          : new Error(`${file.name} couldn’t be read from ${machine.alias}. Check that it is online, then try again.`)
      },
    ),
    cancel: download.cancel,
    discard: download.discard,
  }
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
