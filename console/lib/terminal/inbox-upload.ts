import { api, apiAction, ApiError } from "@/lib/api"
import { filesFor } from "@/lib/folder-upload"
import { keepPage } from "@/lib/keep-page"
import { connectConfig, identityMatchesPin, verifyTicketKey, type RootPin } from "@/lib/terminal/browser-root-key"
import { validTicketSubprotocols } from "@/lib/terminal/browser-ticket"
import {
  loadBrowserTerminal,
  type BrowserTerminalAPI,
  type BrowserTerminalEvent,
  type UploadSource,
} from "@/lib/terminal/browser-terminal-wasm"
import { terminalCloseCodes, ticketCloseCode, workerCloseCode } from "@/lib/terminal/close-codes"
import {
  FILE_TRANSFER_MAX_BATCH_FILES,
  FilePasteError,
  FilePasteUploader,
  filePasteMessage,
  type FilePasteProgress,
} from "@/lib/terminal/file-paste"
import { closeTerminal, startShell } from "@/lib/terminal/queries"

/**
 * Everything about putting files in a machine's Paperboat Inbox over the terminal's end-to-end encrypted
 * browser connection: opening that connection (`openBrowserConnection`, which the terminal page uses for its
 * own shell too) and the one-shot upload the Files page uses (`uploadToInbox`). The transfer itself, chunked
 * and hashed, is `FilePasteUploader`; the terminal adds only the typing of the resulting paths.
 */

export type TerminalRole = "owner" | "viewer" | "interactive"

/** The server's answer to `POST terminal-sessions/{id}/browser-ticket`, or for a machine's own channel `POST machines/{id}/browser-ticket`. */
export type Ticket<Role extends string = TerminalRole> = {
  stream_url: string
  edge_node_id: string
  subprotocols: string[]
  expires_at: string
  role: Role
  machine_id: string
  owner_account_id: string
  root_key_id: string
  root_public_key: string
  root_fingerprint: string
}

/** name: what the person calls the terminal; the machine seals it into a recording made of it. */
export type ConnectionSession = { id: string; machineId: string; name?: string }

/**
 * Checks a ticket against what it was asked for and the machine's pinned key; builds the worker's connect config. A
 * session without an id is the machine's own channel (role "machine"), which has no terminal.
 */
async function ticketConnectConfig(
  browser: BrowserTerminalAPI,
  ticket: Ticket<string>,
  session: Partial<ConnectionSession> & Pick<ConnectionSession, "machineId">,
  fromSequence: string,
): Promise<{ config: Record<string, unknown>; pin: RootPin }> {
  // owner_account_id is the machine's account, whose root signs its certificate; on a team-owned machine it
  // is not the shell's owner, so only the machine is checked here and the worker verifies the certificate.
  if (ticket.machine_id !== session.machineId) throw new Error("The ticket did not match this terminal’s machine.")
  if (!/^[a-zA-Z0-9][a-zA-Z0-9._-]{2,127}$/.test(ticket.edge_node_id))
    throw new Error("The terminal ticket has no valid edge identity.")
  const pin = await verifyTicketKey(
    browser,
    ticket.owner_account_id,
    ticket.root_public_key,
    ticket.root_fingerprint,
    ticket.root_key_id,
  )
  if (!(session.id ? ["owner", "viewer", "interactive"] : ["machine"]).includes(ticket.role))
    throw new Error("The ticket has an invalid access role.")
  if (!validTicketSubprotocols(ticket.subprotocols)) throw new Error("The encrypted terminal ticket is invalid.")
  const expiresAt = Date.parse(ticket.expires_at)
  if (!Number.isFinite(expiresAt) || expiresAt <= Date.now())
    throw new Error("The ticket expired before connecting. Retry for a new one.")
  const streamURL = new URL(ticket.stream_url)
  if (streamURL.protocol !== "wss:" || streamURL.username || streamURL.password || streamURL.hash)
    throw new Error("The terminal service did not provide a secure address.")
  return {
    pin,
    config: connectConfig(
      streamURL.href,
      ticket.subprotocols,
      session.machineId,
      pin,
      session.id
        ? {
            terminal_session_id: session.id,
            terminal_name: session.name,
            role: ticket.role,
            from_sequence: fromSequence,
            // A first attach joins at the live boundary; a reattach from the page's sequence asks the host to resume.
            at_live_boundary: fromSequence === "0",
          }
        : { mode: "machine" },
    ),
  }
}

/**
 * Opens one encrypted connection to a terminal session: a fresh browser key, the server's ticket for it,
 * the checks above, then the worker's connect. Events go to `onEvent` with the connection's id. Resolves
 * null, with the key discarded and any connection left, when `canceled` turns true along the way.
 */
export async function openBrowserConnection<Role extends string = TerminalRole>(
  browser: BrowserTerminalAPI,
  options: {
    session: Partial<ConnectionSession> & Pick<ConnectionSession, "machineId">
    fetchTicket: (browserKeySha256: string) => Promise<Ticket<Role>>
    onEvent: (connectionID: string, pin: RootPin, event: BrowserTerminalEvent) => void
    /** Called with the verified ticket just before connecting. */
    onTicket?: (ticket: Ticket<Role>) => void
    fromSequence?: string
    canceled?: () => boolean
  },
): Promise<{ id: string; ticket: Ticket<Role> } | null> {
  const canceled = options.canceled ?? (() => false)
  const identity = await browser.createIdentity()
  if ("error" in identity) throw new Error(identity.message)
  let identityID = identity.id
  try {
    if (canceled()) return null
    const ticket = await options.fetchTicket(identity.public_key_sha256)
    if (canceled()) return null
    const { config, pin } = await ticketConnectConfig(browser, ticket, options.session, options.fromSequence ?? "0")
    options.onTicket?.(ticket)
    let startedID = ""
    const started = await browser.connect(identityID, config, (event) => options.onEvent(startedID, pin, event))
    if (!started.id) throw new Error(started.message || "The encrypted connection could not be started.")
    startedID = started.id
    identityID = ""
    if (canceled()) {
      browser.leave(startedID)
      return null
    }
    return { id: startedID, ticket }
  } finally {
    if (identityID) browser.discardIdentity(identityID)
  }
}

export const fetchBrowserTicket = <Role extends string = TerminalRole>(path: string, browserKeySha256: string) =>
  api<Ticket<Role>>(path, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ browser_public_key_sha256: browserKeySha256 }),
    cache: "no-store",
  })

/** A failure in words: the terminal's own messages for its limits and closes, and for file errors. */
export function describeUploadFailure(reason: unknown): string {
  if (reason instanceof FilePasteError) return filePasteMessage(reason.code)
  const closed = ticketCloseCode(reason)
  if (closed && reason instanceof ApiError)
    return terminalCloseCodes[closed].message || "The machine could not be reached."
  return reason instanceof Error && reason.message ? reason.message : "The machine could not be reached."
}

/** The machine ended the connection before the upload could start. */
class ConnectionClosed extends Error {
  constructor(
    message: string,
    readonly transient: boolean,
  ) {
    super(message)
  }
}

/** Closes that heal on their own (a machine still ending its last shell, an edge restarting), which the terminal page reconnects through. */
const retryDelays = [2000, 5000, 10_000]
const isTransient = (reason: unknown) => {
  if (reason instanceof ConnectionClosed) return reason.transient
  const closed = reason instanceof ApiError ? ticketCloseCode(reason) : null
  return closed !== null && terminalCloseCodes[closed].phase === "reconnect"
}

/** Runs `attempt` again after each delay while it fails with a close that heals on its own; any other failure ends it. */
export async function retryTransient<T>(
  attempt: () => Promise<T>,
  options: { delays?: number[]; canceled?: () => boolean; wait?: (ms: number) => Promise<unknown> } = {},
): Promise<T> {
  const {
    delays = retryDelays,
    canceled = () => false,
    wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
  } = options
  for (let tried = 0; ; tried++) {
    try {
      return await attempt()
    } catch (reason) {
      if (canceled() || tried >= delays.length || !isTransient(reason)) throw reason
      await wait(delays[tried])
    }
  }
}

const endStates = ["reconnecting", "denied", "closed", "transport-error"]

/**
 * Opens a connection and resolves with its id once the machine has answered on it (`ready`), trying again after a close
 * that heals on its own. `onClosed` hears of the end of a connection that was ready. Resolves null when canceled.
 */
export function connectWhenReady<Role extends string = TerminalRole>(
  browser: BrowserTerminalAPI,
  options: {
    session: Partial<ConnectionSession> & Pick<ConnectionSession, "machineId">
    fetchTicket: (browserKeySha256: string) => Promise<Ticket<Role>>
    ready: (event: BrowserTerminalEvent) => boolean
    onClosed?: (connectionID: string) => void
    canceled?: () => boolean
  },
): Promise<string | null> {
  return retryTransient(
    async () => {
      let settle!: { resolve: () => void; reject: (error: Error) => void }
      const attached = new Promise<void>((resolve, reject) => (settle = { resolve, reject }))
      attached.catch(() => undefined)
      const timer = setTimeout(() => settle.reject(new Error("The machine did not answer in time.")), 30_000)
      let id = ""
      let isReady = false
      try {
        const opened = await openBrowserConnection(browser, {
          session: options.session,
          canceled: options.canceled,
          fetchTicket: options.fetchTicket,
          onEvent: (connectionID, pin, event) => {
            if (event.type === "identity-verified" && !identityMatchesPin(event, options.session.machineId, pin))
              settle.reject(new Error("The machine’s identity did not match."))
            else if (options.ready(event)) settle.resolve()
            else if (event.type === "state" && endStates.includes(event.state ?? "")) {
              const outcome = terminalCloseCodes[workerCloseCode(event) ?? "edge_unavailable"]
              settle.reject(
                new ConnectionClosed(
                  outcome.message || "The connection to the machine was interrupted.",
                  outcome.phase === "reconnect",
                ),
              )
              if (isReady) options.onClosed?.(connectionID)
            }
          },
        })
        if (!opened) return null
        id = opened.id
        await attached
        isReady = true
        return id
      } catch (reason) {
        if (id) browser.leave(id)
        throw reason
      } finally {
        clearTimeout(timer)
      }
    },
    { canceled: options.canceled },
  )
}

/** `current` is the connection's id, "" while it is being opened again. */
export type LastingConnection = { current: () => string; stop: () => void }

/**
 * connectWhenReady for work that outlasts one connection: whenever it ends it is opened again, until `stop`. The first
 * one fails as connectWhenReady does; how long to wait for a later one is the caller's to say.
 */
export async function lastingConnection<Role extends string = TerminalRole>(
  browser: BrowserTerminalAPI,
  options: Omit<Parameters<typeof connectWhenReady<Role>>[1], "onClosed">,
  wait = (ms: number): Promise<unknown> => new Promise((resolve) => setTimeout(resolve, ms)),
): Promise<LastingConnection | null> {
  let id = ""
  let stopped = false
  const canceled = () => stopped || Boolean(options.canceled?.())
  const connect = async () => {
    id = (await connectWhenReady(browser, { ...options, canceled, onClosed: () => ((id = ""), void again()) })) ?? ""
    if (stopped && id) browser.leave(id)
  }
  const again = async () => {
    while (!id && !canceled()) await connect().catch(() => wait(2000))
  }
  await connect()
  if (!id) return null
  return {
    current: () => id,
    stop: () => {
      stopped = true
      if (id) browser.leave(id)
    },
  }
}

/** Bytes and files counted over the whole upload, however many batches it takes. */
export type InboxUploadProgress = FilePasteProgress & { filesDone: number }

/** A batch failed: the files before it (`filesDone`) are already in the Inbox. */
export class InboxUploadFailed extends Error {
  constructor(
    message: string,
    readonly filesDone: number,
  ) {
    super(message)
  }
}

/**
 * Tells the server that the files about to go up the terminal session's connection are for this app: the server
 * checks the app, the session and its machine, and holds the delivery the app collects, whenever it is next opened.
 */
export const holdAppDelivery = (appId: string, sessionId: string, workspace: string, files: { size: number }[]) =>
  api<{ delivery_id: string; machine_id: string }>(
    `apps/${encodeURIComponent(appId)}/deliveries?workspace=${encodeURIComponent(workspace)}`,
    {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({
        terminal_session_id: sessionId,
        file_count: files.length,
        declared_bytes: files.reduce((sum, file) => sum + file.size, 0),
      }),
    },
  )

/** The machine has every file of the delivery: it waits for the app for as long as the machine keeps it, not for minutes. */
const keepAppDelivery = (appId: string, deliveryId: string, workspace: string) =>
  apiAction(
    `apps/${encodeURIComponent(appId)}/deliveries/${encodeURIComponent(deliveryId)}/held?workspace=${encodeURIComponent(workspace)}`,
    { method: "POST" },
  )

/** The file name in an Inbox path as the machine reports it (either kind of separator). It may differ from the uploaded name when the Inbox already held one. */
export const inboxBasename = (path: string) => path.split(/[\\/]/).pop() ?? path

/** The machine takes a few files per batch; the user's files go in as many batches as that needs. */
export const splitBatches = <T>(files: T[], size = FILE_TRANSFER_MAX_BATCH_FILES): T[][] =>
  Array.from({ length: Math.ceil(files.length / size) }, (_, at) => files.slice(at * size, (at + 1) * size))

/**
 * Puts files in a machine's Inbox the way the terminal's upload does, with no terminal shown and nothing
 * typed: a shell session is opened only to carry the connection, and closed when the upload ends or is
 * canceled. It counts toward the plan's browser-terminal limit while it runs. More files than a batch holds go
 * in batches, one after another on the same connection, with one progress. `done` resolves with where the machine
 * published each file (its Inbox paths, in order) and rejects with an `InboxUploadFailed` whose message is safe to show.
 * With `app` the machine holds the files for that app of the account to collect instead (no paths come back).
 */
export function uploadToInbox(
  machine: { id: string; platform?: string },
  workspace: string,
  sources: UploadSource[],
  onProgress: (progress: InboxUploadProgress) => void,
  app?: { id: string },
): { done: Promise<string[]>; cancel: () => void } {
  let canceled = false
  let cancelUpload: () => unknown = () => undefined
  let filesDone = 0
  const letGo = keepPage()
  const done = (async () => {
    let sessionID = ""
    let connection: LastingConnection | null = null
    try {
      const browser = await loadBrowserTerminal()
      // For a phone, a folder's names follow Linux's rules, not those of the machine that keeps the files.
      const files = await filesFor(app ? "linux" : (machine.platform ?? ""), sources)
      sessionID = (await startShell(machine.id, workspace)).id
      if (app) await holdAppDelivery(app.id, sessionID, workspace, files)
      connection = await lastingConnection(browser, {
        session: { id: sessionID, machineId: machine.id },
        canceled: () => canceled,
        fetchTicket: (key) =>
          fetchBrowserTicket(`terminal-sessions/${encodeURIComponent(sessionID)}/browser-ticket`, key),
        ready: (event) => event.type === "attached",
      })
      if (!connection) throw new FilePasteError("canceled")
      const { current } = connection
      let doneBytes = 0
      const receipts: string[] = []
      const totalBytes = files.reduce((sum, file) => sum + file.size, 0)
      const uploader = new FilePasteUploader(
        () => ({ api: browser, connectionID: current() }),
        (progress) =>
          progress &&
          onProgress({
            ...progress,
            fileNumber: filesDone + progress.fileNumber,
            fileCount: files.length,
            transferredBytes: doneBytes + progress.transferredBytes,
            totalBytes,
            filesDone,
          }),
      )
      cancelUpload = () => uploader.cancel()
      for (const batch of splitBatches(files)) {
        if (canceled) throw new FilePasteError("canceled")
        await uploader.upload(batch, app?.id)
        receipts.push(...uploader.receipts)
        filesDone += batch.length
        doneBytes += batch.reduce((sum, file) => sum + file.size, 0)
      }
      if (app) await keepAppDelivery(app.id, sessionID, workspace)
      return receipts
    } catch (reason) {
      throw new InboxUploadFailed(canceled ? "Upload canceled." : describeUploadFailure(reason), filesDone)
    } finally {
      letGo()
      connection?.stop()
      if (sessionID) void closeTerminal(machine.id, sessionID).catch(() => undefined)
    }
  })()
  return {
    done,
    cancel: () => {
      canceled = true
      void cancelUpload()
    },
  }
}
