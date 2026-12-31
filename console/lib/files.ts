"use client"

import { queryOptions } from "@tanstack/react-query"
import { queryKeys } from "@/lib/query-keys"
import { allPages, api, idempotencyKey, type Data, type Schemas } from "@/lib/api"
import { contentSize } from "@/lib/folder-upload"
import { formatBytes } from "@/lib/format"
import { vaultCrypto } from "@/lib/envvault/crypto"
import { pipedInboxFile } from "@/lib/inbox-download"
import { keepPage } from "@/lib/keep-page"
import { inboxBasename, InboxUploadFailed, uploadToInbox } from "@/lib/terminal/inbox-upload"
import type { InboxSend } from "@/lib/terminal/browser-terminal-wasm"
import { clean } from "@/lib/terminal/details"
import { machines, type MachineChannels } from "@/lib/terminal/machine-channel"
import { resourceId, type OperationOrResource, type Tunnel } from "@/lib/tunnels"

/*
 * Files: each machine's Paperboat Inbox (Downloads/Paperboat on the machine unless changed there), where files
 * sent from the console, dropped into a terminal, sent with `pb send` or approved from a teammate
 * land. Paperboat neither keeps nor sees file names or contents: the machine answers every call live
 * over the page's end-to-end encrypted channel (lib/terminal/machine-channel.ts), so an offline machine's Inbox is
 * unavailable until it is back.
 */

export type InboxFile = {
  /** Its own at any depth: every call about a file or folder takes it. */
  id: string
  name: string
  /** 0 for a folder. */
  size: number
  received_at: string
  folder?: boolean
  /** What a folder in the Inbox holds itself, counted up to 1,000. */
  items?: number
  /** Who sent it, when the machine knows; each can be missing. */
  sender_name?: string
  sender_machine?: string
}
/**
 * A machine's Inbox right now, newest first (`total`; the list holds the newest 200), or one level of a folder in it
 * (`left_out`: it holds links, which aren't listed).
 */
export type InboxListing = { total: number; items: InboxFile[]; left_out?: boolean }

/** A Team Inbox request as `GET /v1/team-inbox/requests` lists it (teaminbox.Request). */
export type InboxRequest = Schemas["TeamInboxRequest"]

/** What naming a send's files needs of it: a request, or a send that waits for a phone (`phone`). */
export type NamedSend = Pick<InboxRequest, "request_id" | "file_count" | "total_bytes" | "stored"> &
  Partial<Pick<InboxRequest, "sealed_manifest" | "manifest_digest" | "stored_uploaded">> & { phone?: boolean }

/** What a request row says about its files. */
export type RequestFiles = { title: string; more: number; encrypted: boolean }

/** A request's files, as the machine or vault that holds the key to their sealed list names them. */
export type NamedFile = { basename: string; size: number; sha256: string }

/**
 * The single place a request's files become words. Paperboat has only the number and size the sender declared; `opened`
 * is the list, and one that says something else is not shown as if it were that.
 */
export function displayRequestFiles(request: NamedSend, opened?: NamedFile[]): RequestFiles {
  const count = request.file_count
  const counted = `${count} ${count === 1 ? "file" : "files"}`
  if (opened && !matches(request, opened))
    return { title: `${counted} declared, but the file list differs`, more: 0, encrypted: false }
  if (opened?.[0]) return { title: opened[0].basename, more: opened.length - 1, encrypted: false }
  const title = request.stored ? (count > 1 ? `${count} encrypted files` : "Encrypted file") : counted
  return { title, more: 0, encrypted: request.stored }
}

/** Whether an opened list is the number of files and the size the sender declared. */
const matches = (request: NamedSend, files: NamedFile[]) =>
  files.length === request.file_count && files.reduce((sum, file) => sum + file.size, 0) === request.total_bytes

type FileListGrant = Data<"/v1/team-inbox/files", "post">["grants"][number]

/**
 * The file names of live requests: this account's machine that receives (or sent) them opens each list and answers over
 * the page's encrypted channel. A request whose machine does not answer is left out.
 */
export async function liveNames(
  requests: NamedSend[],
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
        .then((answer) =>
          answer.lists?.filter((one) => grant.lists?.some((list) => list.request_id === one.request_id)),
        )
        .catch(() => undefined),
    ),
  )
  const named: Record<string, NamedFile[]> = {}
  for (const { request_id, files } of answers.flatMap((lists) => lists ?? [])) {
    if (requests.some((one) => one.request_id === request_id))
      named[request_id] = files.map((file) => ({ ...file, basename: clean(file.basename, 255) }))
  }
  return named
}

let asked: NamedSend[] = []
let answer: Promise<Record<string, NamedFile[]>> | undefined

/** One request's names (`null`: its machine did not answer). The rows of a list ask one by one and share one question. */
export function liveNamesOf(request: NamedSend, workspace: string): Promise<NamedFile[] | null> {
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
type StoredManifest = {
  request_id: string
  manifest_digest: string
  sealed_manifest: string
  grant: string
  writer_public: string
}

const storedNameSteps = {
  grants: async (ids: string[]) =>
    (
      await api<{ grants: ManifestGrant[] }>(
        `team-inbox/manifest-grants?${ids.map((id) => `request_id=${encodeURIComponent(id)}`).join("&")}`,
      )
    ).grants,
  open: async (manifests: StoredManifest[]) =>
    (await vaultCrypto<{ names: Record<string, NamedFile[]> }>({ action: "stored-names", stored_manifests: manifests }))
      .names,
}

/**
 * The file names of stored requests, read in the unlocked ENV vault worker: it opens this account's grant (the
 * manifest key, never the content key), checks the source machine's signature and the digest, and decrypts the list.
 * A request without a grant is left out and stays encrypted.
 */
export async function storedNames(
  requests: InboxRequest[],
  steps = storedNameSteps,
): Promise<Record<string, NamedFile[]>> {
  const sealed = new Map(requests.filter((r) => r.stored && r.sealed_manifest).map((r) => [r.request_id, r]))
  if (sealed.size === 0) return {}
  const manifests = (await steps.grants([...sealed.keys()])).flatMap((grant) => {
    const request = sealed.get(grant.request_id)
    return request?.sealed_manifest
      ? [
          {
            request_id: request.request_id,
            manifest_digest: request.manifest_digest,
            sealed_manifest: request.sealed_manifest,
            grant: grant.sealed,
            writer_public: grant.writer_public,
          },
        ]
      : []
  })
  if (manifests.length === 0) return {}
  const names = await steps.open(manifests)
  return Object.fromEntries(Object.entries(names).filter(([id]) => sealed.has(id)))
}

const filePath = (machineId: string, fileId: string) =>
  `machines/${encodeURIComponent(machineId)}/inbox/${encodeURIComponent(fileId)}`

export const fileKeys = {
  /** Every machine's Inbox listing; refreshed after a send or delete. */
  inboxes: ["inbox"] as const,
  requests: queryKeys.inboxRequests,
}

/** Every file and folder of the Inbox, newest first: the machine answers 200 at a time. */
const listInbox = async (machineId: string, workspace: string) => {
  const files = new Map<string, InboxListing["items"][number]>()
  for (let offset = 0; ;) {
    const page = await machines.request<InboxListing>(machineId, workspace, { action: "inbox-list", offset })
    // One that arrived while reading moves the others on: each is listed once.
    for (const file of page.items) files.set(file.id, file)
    offset += page.items.length
    if (!page.items.length || offset >= page.total) return { ...page, items: [...files.values()], total: files.size }
  }
}

/** One level of a folder in an Inbox, at any depth; at most 1,000 of `total`. */
export const listInboxFolder = (machineId: string, workspace: string, folderId: string) =>
  machines.request<InboxListing>(machineId, workspace, { action: "inbox-list", file_id: folderId })

/** The machine answers live, so poll gently and let a 409 machine_offline stand. */
const live = { refetchInterval: 30_000, retry: false } as const

/** What a folder in an Inbox holds, read live from the machine. */
export const inboxFolderQuery = (machineId: string, workspace: string, folderId: string) =>
  queryOptions({
    queryKey: [...fileKeys.inboxes, machineId, folderId],
    queryFn: () => listInboxFolder(machineId, workspace, folderId),
    ...live,
  })

/** How large it is, as a row says it: a folder by what it holds. */
export function inboxSize({ size, folder, items = 0 }: Pick<InboxFile, "size" | "folder" | "items">) {
  if (!folder) return formatBytes(size)
  return `${items.toLocaleString("en")}${items >= 1000 ? "+" : ""} ${items === 1 ? "item" : "items"}`
}

/** Who sent it, as a row says it; nothing when the machine does not know. */
export function inboxFrom({ sender_name, sender_machine }: Pick<InboxFile, "sender_name" | "sender_machine">) {
  const from = [sender_name, sender_machine].filter(Boolean).join(" on ")
  return from && `From ${from}`
}

/** What several of an Inbox's files and folders are called together; one goes by its name. */
export function inboxNames(files: InboxFile[]) {
  if (files.length === 1) return files[0].name
  const folders = files.filter((file) => file.folder).length
  return `${files.length} ${!folders ? "files" : folders === files.length ? "folders" : "files and folders"}`
}

/** The most files and folders one link leads to (the server's file_ids). */
export const maxSharedFiles = 100

/** One machine's Inbox, read live from the machine, newest first. */
export const inboxQuery = (machineId: string, workspace: string) =>
  queryOptions({
    queryKey: [...fileKeys.inboxes, machineId],
    queryFn: () => listInbox(machineId, workspace),
    ...live,
  })

/** Every file request waiting for your answer. */
export const waitingRequestsQuery = (workspace: string) =>
  queryOptions({
    queryKey: [...fileKeys.requests(workspace), "for-me"],
    queryFn: ({ signal }) =>
      allPages<InboxRequest>("team-inbox/requests", { workspace, state: "pending", owner: "mine" }, signal),
    refetchInterval: 60_000,
  })

/** Every transfer on its way, and every file kept for a computer that is offline. */
export const transfersQuery = (workspace: string) =>
  queryOptions({
    queryKey: [...fileKeys.requests(workspace), "transfers"],
    queryFn: ({ signal }) => allPages<InboxRequest>("team-inbox/requests", { workspace, state: "transfer" }, signal),
    // Often only while something moves; the bell looks for new ones once a minute too.
    refetchInterval: ({ state }) =>
      state.data?.some((one) => one.status === "approved" && !["done", "failed"].includes(one.transfer_state ?? ""))
        ? 30_000
        : 60_000,
  })

const post = <T>(path: string, body?: unknown) =>
  api<T>(path, {
    method: "POST",
    headers: { "idempotency-key": idempotencyKey(), "content-type": "application/json" },
    body: JSON.stringify(body ?? {}),
  })

export const deleteInboxFile = (machineId: string, workspace: string, fileId: string) =>
  machines.request(machineId, workspace, { action: "inbox-delete", file_id: fileId })

/** Sends an Inbox file to one of the account's app machines: a machine keeps a copy until the app collects it. */
export async function sendInboxFileToPhone(machineId: string, fileId: string, appId: string, workspace: string) {
  const letGo = keepPage() // the send ends with the page until the copy is complete
  try {
    // A large file on a slow disk: the machine answers after a while that it is still copying, and is asked again.
    for (let delivery: string | undefined; ;) {
      const answer = await post<Data<"/v1/machines/{machine_id}/inbox/{file_id}/send", "post">>(
        `${filePath(machineId, fileId)}/send?${new URLSearchParams({ workspace })}`,
        { app_id: appId, ...(delivery && { delivery_id: delivery }) },
      )
      if (!answer.copying) return
      delivery = answer.delivery_id
    }
  } finally {
    letGo()
  }
}

/** The server lets a team's machine keep and send files for the team's computers and for teammates', not for one's own. */
export const teamMachineCarries = (
  to: { owner_team_id?: string | null; owner_account?: string },
  me: string | undefined,
) => Boolean(to.owner_team_id) || (Boolean(to.owner_account) && to.owner_account !== me)

/** Who can keep files for an offline computer: storage (`stored`), or one of the machines. */
export const holdersQuery = (source: string, destination: string, workspace: string) =>
  queryOptions({
    queryKey: ["inbox-holders", workspace, source, destination],
    queryFn: ({ signal }) =>
      api<Data<"/v1/team-inbox/holders">>(
        `team-inbox/holders?${new URLSearchParams({ source_machine_id: source, destination_machine_id: destination, workspace })}`,
        { signal },
      ),
    refetchInterval: 30_000,
  })

/** Takes back files that wait: the kept copy is deleted. */
export const cancelRequest = (request: InboxRequest) =>
  post(`team-inbox/requests/${encodeURIComponent(request.request_id)}/cancel`)

/** Why files that a machine or storage keeps have not arrived; undefined when nothing waits. */
export function waitingText(request: InboxRequest, to: string): string | undefined {
  const holder = request.held_machine_name || "a machine"
  switch (request.waiting) {
    case "uploading":
      return `Not sent completely to ${holder}. If it isn’t still sending, cancel it and send again.`
    case "approval":
      return `Waiting on ${holder} until ${to}’s owner accepts.`
    case "holder_offline":
      return `${holder} keeps the files and is offline. They arrive when both machines are on.`
    case "holder_signed_out":
      return `Nobody allowed to send to ${to} is signed in on ${holder}. Run pb login there.`
    case "destination_offline":
      return `Waiting on ${holder} for ${to}. ${holder} must be on when ${to} comes back.`
    case "destination_starting":
      return `Waiting on ${holder} until Paperboat has started on ${to}.`
    case "delivering":
      return `On its way from ${holder}.`
  }
  if (!request.stored || !["pending", "approved", "consumed"].includes(request.status)) return
  return request.status === "pending"
    ? `Waiting in storage until ${to}’s owner accepts.`
    : `Waiting in storage for ${to}.`
}

/** Why the machine's own pb send did not arrive, by its error code. */
function inboxSendFailure(code: string | undefined, from: string, to: string) {
  switch (code) {
    case "holder_unavailable":
      return "The machine chosen to hold these files can’t anymore. Send again."
    case "receiver_key_missing":
      return `${to} has not registered the key that waiting files are encrypted for. It does that when Paperboat starts there. Send again then.`
    case "machine_offline":
      return `${to} is offline. Try again when it is back.`
    case "destination_storage_full":
    case "destination_cannot_store":
      return `${to} has no room for it.`
    case "destination_file_system_limit":
    case "file_transfer_limit_exceeded":
      return `This file is too large for ${to}.`
    case "destination_busy":
      return `${to} is receiving too many files. Try again in a moment.`
    default:
      return `${from} couldn’t send the file. Check the file on ${from} or run pb send there to see why.`
  }
}

/** Who carries the file, once it is known: the machine that holds it, or this page. */
export type InboxSendUpdate = { by?: "machine" | "page"; fraction: number }

/**
 * Sends an Inbox file to another machine. The machine that holds it does so itself, as pb send there, and finishes even
 * when the page closes. When it answers that it isn't signed in as this person, before anything was sent, the page
 * carries the file instead: read from the one machine while it is uploaded to the other, with this person's own rights.
 * A send that has started never changes its way.
 */
export function sendInboxFile(
  from: { id: string; alias: string },
  workspace: string,
  file: InboxFile,
  /** `holderId`: the destination is offline, and this machine keeps the file for it ("": storage does). */
  to: { id: string; label: string; holderId?: string; remove?: boolean },
  onUpdate: (update: InboxSendUpdate) => void,
  steps = {
    request: machines.request,
    piped: pipedInboxFile,
    upload: uploadToInbox,
    wait: (ms: number): Promise<unknown> => new Promise((resolve) => setTimeout(resolve, ms)),
  },
): { done: Promise<void>; cancel: () => void } {
  let canceled = false
  let cancelUpload = () => undefined as void
  const run = async () => {
    const ask = {
      action: "inbox-send" as const,
      send_id: idempotencyKey(),
      file_id: file.id,
      machine_id: to.id,
      ...(to.holderId && { holder_id: to.holderId }),
      ...(to.remove && { remove: true }),
    }
    let answer = await steps.request<InboxSend>(from.id, workspace, ask)
    for (let lost = 0; answer.state === "starting" || answer.state === "sending";) {
      if (canceled) return
      const { state, sent, size } = answer
      onUpdate({ by: state === "sending" ? "machine" : undefined, fraction: size ? sent / size : 0 })
      await steps.wait(state === "sending" ? 1000 : 300)
      try {
        answer = await steps.request<InboxSend>(from.id, workspace, { ...ask, poll: true })
        lost = 0
      } catch {
        if (++lost > 10)
          throw new Error(
            `The connection to ${from.alias} was lost. It may still be sending; look in ${to.label}’s Inbox.`,
          )
      }
    }
    if (canceled) return
    if (answer.state === "failed") throw new Error(inboxSendFailure(answer.error, from.alias, to.label))
    if (answer.state !== "not_signed_in") return
    // The page can only carry a file, not a folder, and only to a machine that is on.
    if (file.folder || to.holderId !== undefined)
      throw new Error(`${from.alias} isn’t signed in to pb as you. Run pb login there, then send again.`)

    onUpdate({ by: "page", fraction: 0 })
    const { etag, sha256, size } = answer
    const source = steps.piped({ machineId: from.id, workspace, file: { ...file, size }, etag, sha256 })
    const upload = steps.upload(to, workspace, [source], ({ transferredBytes, totalBytes }) =>
      onUpdate({ by: "page", fraction: totalBytes ? transferredBytes / totalBytes : 0 }),
    )
    cancelUpload = upload.cancel
    try {
      await upload.done
    } catch (error) {
      if (source.failure())
        throw new Error(`${file.name} couldn’t be read from ${from.alias}. Check that it is online, then try again.`)
      throw error
    } finally {
      source.cancel()
    }
  }
  return {
    done: run(),
    cancel: () => {
      canceled = true
      cancelUpload()
    },
  }
}

/**
 * Sends new files to computers that are offline, one after another with the function it answers. A browser has no machine identity to encrypt for that computer with, so
 * one of the person's own machines (`from`) takes the files over its encrypted connection and sends them on as pb send
 * there does, encrypted for each computer: into storage, or to the machine that keeps them. They are uploaded once, and its
 * own copy is deleted with the last send.
 */
export function sendForLater(
  from: { id: string; alias: string; platform?: string },
  workspace: string,
  files: File[],
  /** How many computers get them. */
  computers: number,
  steps = { upload: uploadToInbox, list: listInbox, send: sendInboxFile },
) {
  let left = computers
  // The files from this one on did not reach every computer, so `from` keeps them.
  let keepFrom = files.length
  let upload: ReturnType<typeof uploadToInbox> | undefined
  let uploaded: Promise<{ receipts: string[]; items: InboxFile[] }> | undefined
  const total = files.reduce((sum, file) => sum + file.size, 0)
  return (
    to: { id: string; label: string; holderId: string },
    onProgress: (transferredBytes: number, filesDone: number) => void,
  ): { done: Promise<void>; cancel: () => void } => {
    const last = --left === 0
    upload ??= steps.upload(from, workspace, files, ({ transferredBytes }) => onProgress(transferredBytes, 0))
    uploaded ??= upload.done.then(
      async (receipts) => ({ receipts, items: (await steps.list(from.id, workspace)).items }),
      (error: Error) => {
        // What reached `from` has not been sent on.
        throw new InboxUploadFailed(error.message, 0)
      },
    )
    const done = uploaded.then(async ({ receipts, items }) => {
      for (const [index, file] of files.entries()) {
        // Never by the name it had here: an older file can have that, and would be sent and deleted.
        const receipt = receipts[index]
        const item = receipt ? items.find((entry) => entry.name === inboxBasename(receipt)) : undefined
        try {
          if (!item) throw new Error(`${file.name} reached ${from.alias} but isn’t in its Inbox. Send it from there.`)
          const remove = last && index < keepFrom
          await steps.send(from, workspace, item, { ...to, remove }, () => undefined).done
        } catch (error) {
          keepFrom = Math.min(keepFrom, index)
          throw new InboxUploadFailed((error as Error).message, index)
        }
        onProgress(total, index + 1)
      }
    })
    return { done, cancel: upload.cancel }
  }
}

/**
 * Why files are too large together for one link, before any is copied: the server's own sentence (connectorprotocol
 * SharedTooLarge). Undefined when they fit or the limit isn't known yet; the server checks again.
 */
export function sharedTooLarge(files: { size: number }[], maxBytes: number | undefined): string | undefined {
  const total = files.reduce((sum, file) => sum + contentSize(file), 0)
  if (maxBytes === undefined || total <= maxBytes) return undefined
  return `Up to ${Math.floor(maxBytes / 2 ** 20)} MB can be shared as one link. Send more with pb send.`
}

/** One link (a temporary tunnel) to 1 to 100 files and folders already in a machine's Inbox. */
export const shareInboxFiles = async (
  machineId: string,
  fileIds: string[],
  input: { access: Tunnel["access_mode"]; people?: string[]; hours: number; workspace: string },
) =>
  resourceId(
    await post<OperationOrResource>(
      `machines/${encodeURIComponent(machineId)}/inbox/share?${new URLSearchParams({ workspace: input.workspace })}`,
      {
        file_ids: fileIds,
        access_mode: input.access,
        ...(input.people?.length && { allowed_emails: input.people }),
        expires_at: new Date(Date.now() + input.hours * 3_600_000).toISOString(),
      },
    ),
  )

export const decideRequest = (request: InboxRequest, decision: "approve" | "decline") =>
  post(`team-inbox/requests/${encodeURIComponent(request.request_id)}/${decision}`, {
    expected_generation: request.decision_generation,
  })

/**
 * Shares new files and folders as one link without the server in their path: they go into the machine's Inbox over
 * the terminal's encrypted connection (the same upload as Send files), then they are shared from there like any
 * others. Answers the new tunnel's ID. `steps` are the three calls, so a test can stand in for them.
 */
export function shareNewFiles(
  input: {
    machine: { id: string; platform?: string }
    workspace: string
    files: File[]
    access: Tunnel["access_mode"]
    people?: string[]
    hours: number
  },
  onProgress: (fraction: number) => void,
  steps = { upload: uploadToInbox, list: listInbox, share: shareInboxFiles },
): { done: Promise<string>; cancel: () => void } {
  const upload = steps.upload(input.machine, input.workspace, input.files, ({ transferredBytes, totalBytes }) =>
    onProgress(totalBytes ? transferredBytes / totalBytes : 0),
  )
  const done = upload.done.then(async (receipts) => {
    const { items } = await steps.list(input.machine.id, input.workspace)
    const ids = input.files.map((file, index) => {
      // The machine may have renamed it ("name (2).html") when the Inbox already held that name.
      const name = receipts[index] ? inboxBasename(receipts[index]) : file.name
      const item = items.find((entry) => entry.name === name)
      if (!item)
        throw new Error(
          `${file.name} reached the machine but isn’t in its Inbox yet. Share it from its row in a moment.`,
        )
      return item.id
    })
    return steps.share(input.machine.id, ids, {
      access: input.access,
      ...(input.people?.length && { people: input.people }),
      hours: input.hours,
      workspace: input.workspace,
    })
  })
  return { done, cancel: upload.cancel }
}

/** The machine a share dialog hosts on: the chosen one, else the first. A dialog opened from one machine's page is
 *  pinned to it, so a machine that cannot host leaves no destination rather than silently hosting on another. */
export function pickHost<T>(hosts: T[], isChosen: (host: T) => boolean, pinned: boolean): T | undefined {
  return hosts.find(isChosen) ?? (pinned ? undefined : hosts[0])
}
