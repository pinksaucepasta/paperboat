import type { HistoryPage } from "@/lib/terminal/history"

export type BrowserTerminalEvent = {
  type: string
  connection_id?: string
  state?: string
  code?: string
  /** Close-state events: the raw WebSocket close number, for diagnostics only; never branched on. */
  close?: number
  /** connection_lost only: why the WASM ended the socket itself; absent when it was closed from outside. */
  transport_cause?: string
  message?: string
  /** `closed` state at the remote process's end: "exited 143 (SIGTERM)", and the shell-style code. */
  exit_status?: string
  exit_code?: number
  owner_account_id?: string
  machine_id?: string
  root_key_id?: string
  role?: string
  columns?: number
  rows?: number
  first_attachment?: boolean
  from_sequence?: string
  start_sequence?: string
  next_sequence?: string
  data?: Uint8Array
  channel?: number
  screen?: Uint8Array
  screen_sequence?: string
  /** `attached` events: the host replays from the page's sequence; keep the screen. */
  resumed?: boolean
  /** `attached` events: the reattach fell back past compacted output to a fresh screen with the gap marker. */
  gap?: boolean
  capability?: string
  payload?: unknown
  /** `attached` events: the session's live recording (shared/recording State), or null. */
  recording?: unknown
  /** `probe` events: the request id `probe()` returned. */
  request_id?: string
}

/** A request on a machine channel and the answer to an Inbox read (shared/machinechannel on the Go side). */
export type MachineRequest = {
  action: "inbox-list" | "inbox-read" | "inbox-delete" | "inbox-send" | "terminal-details"
  /** A file or folder in the Inbox, at any depth; with `inbox-list`, a folder whose content is listed. A folder reads as a zip. */
  file_id?: string
  offset?: number
  length?: number
  etag?: string
  send_id?: string
  machine_id?: string
  /** The machine that keeps the file while `machine_id` is offline; absent: the one asked. */
  holder_id?: string
  /** Delete the file from the Inbox once it was sent. */
  remove?: boolean
  poll?: boolean
  session_ids?: string[]
  lists?: {
    request_id: string
    app_id?: string
    manifest_digest?: string
    sealed_manifest?: string
    sealed_key?: string
    writer_public?: string
  }[]
  /** The server's signature that this account may ask about `session_ids` (POST terminal-sessions/details) or `lists` (team-inbox/files). */
  grant?: string
}
/** How far the machine is with the send `send_id` names; `error` is pb send's code. */
export type InboxSend = { size: number; sent: number } & (
  | { state: "starting" | "sending" | "sent" }
  | { state: "failed"; error?: string }
  /** The machine is signed in as somebody else or not at all: it sent nothing and will not. */
  | { state: "not_signed_in"; etag: string; sha256: string }
)
export type InboxRange = { name: string; size: number; etag: string; offset: number; length: number }

/** A file another machine holds, read as it is sent: each read continues the last one, or starts over at its offset. */
export type PipedFile = {
  name: string
  size: number
  sha256: string
  read(from: number): Promise<Uint8Array<ArrayBuffer>>
}
export type UploadSource = File | PipedFile

export type BrowserTerminalAPI = {
  createIdentity(): Promise<{ id: string; public_key_sha256: string } | { error: string; message: string }>
  inspectRoot(
    publicKey: string,
  ): Promise<{ root_key_id: string; fingerprint: string } | { error: string; message: string }>
  discardIdentity(id: string): void
  connect(
    identityID: string,
    config: Record<string, unknown>,
    callback: (event: BrowserTerminalEvent) => void,
  ): Promise<{ id?: string; error?: string; message?: string }>
  sendInput(id: string, data: Uint8Array): Promise<void | { error: string; message: string }>
  resize(id: string, columns: number, rows: number): Promise<void | { error: string; message: string }>
  ack(id: string, nextSequence: string): Promise<void | { error: string; message: string }>
  hashFile(file: File): Promise<{ sha256: string } | { error: string; message: string }>
  /** The headers that make a folder's files the tar pb send makes (cli/internal/browserterminal/folder.go). */
  packFolder(request: {
    platform: string
    name: string
    paths: string[]
    /** -1 for a folder. */
    sizes: number[]
  }): Promise<{ layout: string; data: Uint8Array<ArrayBuffer> } | { error: string; message: string }>
  fileRequest(
    id: string,
    request: Record<string, unknown>,
  ): Promise<{ result?: unknown; error?: string; message?: string }>
  /**
   * Streams the file into a created transfer from `offset`. Called again with the offset it last answered, it resolves
   * with the next progress (within seconds) until `done`: the machine has the whole file.
   */
  uploadFile(
    id: string,
    upload: { transfer_id: string; offset: number },
    file: UploadSource,
  ): Promise<{ result?: { offset: number; done: boolean }; error?: string; message?: string }>
  /** Inspector channels only (`mode: "inspector"`): one daemon inspector API call. */
  inspectorRequest(
    id: string,
    payload: Record<string, unknown>,
  ): Promise<{ result?: unknown; error?: string; message?: string }>
  /** Terminal channels: start or stop recording the attached session; the machine applies the team's rules. */
  recordingControl(
    id: string,
    action: "record-start" | "record-stop",
  ): Promise<{ result?: unknown; error?: string; message?: string }>
  /**
   * Recording channels only (`mode: "recording"`): replays the ticket's recording as one stream of output events
   * (segment files, each behind a 4-byte big-endian length), then one recording_stream_end event.
   */
  recordingRead(
    id: string,
    recordingID: string,
  ): Promise<{
    result?: { recording_id: string; segments: number; bytes: number; final: boolean }
    error?: string
    message?: string
  }>
  /** Machine channels only (`mode: "machine"`): one request to the machine itself (shared/machinechannel). */
  /** A page of the output before `before` ("0": the newest, with the screen), for the terminal's owner. */
  history(id: string, before: string): Promise<{ result?: HistoryPage; error?: string; message?: string }>
  machineRequest(id: string, payload: MachineRequest): Promise<{ result?: unknown; error?: string; message?: string }>
  /** Machine channels only: one range of an Inbox file, at most 1 MiB. */
  machineRead(
    id: string,
    payload: MachineRequest,
  ): Promise<{ result?: InboxRange; data?: Uint8Array<ArrayBuffer>; error?: string; message?: string }>
  /** This window gained focus: the machine sizes the shell to the typing window that was last active. */
  activity(id: string): Promise<void | { error: string; message: string }>
  /** Whether this window is on screen: the machine calls nobody to a terminal they look at. */
  visible(id: string, visible: boolean): Promise<void | { error: string; message: string }>
  /** Asks the machine for its screen again, which comes as another `attached` event. */
  resync(id: string): Promise<void | { error: string; message: string }>
  /** Asks the machine for a heartbeat reply, delivered as a `probe` event carrying the returned request id. */
  probe(id: string): Promise<{ request_id: string } | { error: string; message: string }>
  leave(id: string): void
}

/** The arguments the recording calls pass to the WASM (lib/wasm-boundary.test.ts calls the built module with them). */
export const recordingArgs = {
  control: (id: string, action: "record-start" | "record-stop") => [id, action],
  read: (id: string, recordingID: string) => [id, recordingID],
}

// Ported unchanged from paperboat-dashboard; the worker and WASM live in public/terminal.
// Keep private keys, TLS, broadcast verification and socket congestion off the UI
// thread. Only authenticated terminal bytes cross this boundary.
let runtimePromise: Promise<BrowserTerminalAPI> | undefined

/** The shared worker stopped; the next loadBrowserTerminal() starts a fresh one. */
export class WorkerStopped extends Error {
  /** record: the trigger, its detail, when it fired and the call the worker last answered (method and time). */
  constructor(
    readonly trigger: WorkerStopTrigger,
    readonly record: string,
  ) {
    super("The terminal worker stopped. Reconnect to resume.")
  }
}

/** Which of the ways the worker stopped, so a report names it (the message is the same for all). */
export type WorkerStopTrigger =
  "worker-error" | "message-error" | "fatal" | "call-timeout" | "post-failed" | "callback-error"

// When the page last woke from a freeze (Page Lifecycle `resume`).
let resumedAt = 0
if (typeof document !== "undefined") document.addEventListener("resume", () => (resumedAt = performance.now()))

/** A piped file as the worker takes it: it asks the port for the bytes from an offset; no answer in bytes is a failed read. */
class PortFile {
  readonly size: number
  readonly port: MessagePort
  constructor(file: PipedFile) {
    const { port1, port2 } = new MessageChannel()
    port1.onmessage = ({ data }) =>
      void file.read(data as number).then(
        (bytes) => port1.postMessage(bytes, [bytes.buffer]),
        () => port1.postMessage(null),
      )
    this.size = file.size
    this.port = port2
  }
}

function nextTask(run: () => void) {
  const { port1, port2 } = new MessageChannel()
  port1.onmessage = () => {
    port1.close()
    run()
  }
  port2.postMessage(null)
}

async function startRuntime(): Promise<BrowserTerminalAPI> {
  const worker = new Worker(`/terminal/browser-terminal-worker.js?v=${process.env.NEXT_PUBLIC_TERMINAL_VERSION}`, {
    type: "module",
    name: "paperboat-terminal",
  })
  type Pending = {
    resolve: (value: unknown) => void
    reject: (error: Error) => void
    timer: number
    bytes: number
    method: string
  }
  const pending = new Map<number, Pending>()
  const callbacks = new Map<number, (event: BrowserTerminalEvent) => void>()
  const connections = new Map<string, number>()
  let sequence = 0
  let pendingBytes = 0
  let stopped = false
  let stopTrigger: WorkerStopTrigger = "worker-error"
  let stopRecord = ""
  let lastAnswered = "none"
  const fail = (trigger: WorkerStopTrigger, detail = "") => {
    if (stopped) return
    stopped = true
    stopTrigger = trigger
    stopRecord = `${trigger}${detail ? `: ${detail}` : ""} at ${new Date().toISOString()}; last answered ${lastAnswered}`
    console.warn(`paperboat terminal worker stopped: ${stopRecord}`)
    worker.terminate()
    runtimePromise = undefined
    for (const request of pending.values()) {
      window.clearTimeout(request.timer)
      request.reject(new WorkerStopped(trigger, stopRecord))
    }
    pending.clear()
    pendingBytes = 0
    const active = [...connections]
    connections.clear()
    for (const [id, callbackID] of active) {
      try {
        callbacks.get(callbackID)?.({
          type: "state",
          connection_id: id,
          state: "reconnecting",
          code: "connection_failed",
        })
      } catch {
        /* Cleanup must finish even if a renderer callback failed. */
      }
    }
    callbacks.clear()
  }
  worker.onerror = (event) => fail("worker-error", event?.message)
  worker.onmessageerror = () => fail("message-error")
  const call = <T>(method: string, args: unknown[], bytes = 0, callbackID?: number, timeoutMs = 20000): Promise<T> => {
    if (stopped) return Promise.reject(new WorkerStopped(stopTrigger, stopRecord))
    // Include the transferred-but-not-yet-admitted input in the bound, rather
    // than letting the browser's worker mailbox become an unbounded queue.
    if (pending.size >= 32 || pendingBytes + bytes > (1 << 20) + 4096)
      return Promise.reject(new Error("Too much input was sent at once. Wait a second before typing again."))
    const id = ++sequence
    return new Promise<T>((resolve, reject) => {
      let started = performance.now()
      // A frozen page wakes with every timer due while the worker's answers still wait in the
      // queue; only a call that stayed unanswered while the page ran has failed.
      const expire = () => {
        if (resumedAt > started) {
          started = performance.now()
          timer = window.setTimeout(expire, timeoutMs)
          pending.get(id)!.timer = timer
          return
        }
        fail("call-timeout", method)
      }
      let timer = window.setTimeout(expire, timeoutMs)
      pending.set(id, { resolve: (value) => resolve(value as T), reject, timer, bytes, method })
      pendingBytes += bytes
      try {
        const transfer = args.flatMap((arg): Transferable[] =>
          arg instanceof Uint8Array ? [arg.buffer as ArrayBuffer] : arg instanceof PortFile ? [arg.port] : [],
        )
        worker.postMessage({ type: "call", id, method, args, callbackID }, transfer)
      } catch {
        fail("post-failed", method)
      }
    })
  }
  worker.onmessage = ({ data }) => {
    if (stopped) return
    if (data.type === "fatal") {
      fail("fatal", String(data.reason ?? ""))
      return
    }
    if (data.type === "result") {
      const request = pending.get(data.id)
      if (!request) return
      pending.delete(data.id)
      lastAnswered = `${request.method} at ${new Date().toISOString()}`
      pendingBytes -= request.bytes
      window.clearTimeout(request.timer)
      if (data.error) request.reject(new Error("The terminal couldn’t finish that request. Reconnect and try again."))
      else request.resolve(data.value)
      return
    }
    if (data.type === "events") {
      // The worker permits a bounded window in flight. Return each credit only
      // after Ghostty has parsed it, including while this page is hidden.
      // A task boundary lets connect RPC promises settle before events. A message
      // task, not a timer: Chrome delays timers in a hidden tab to once a second or
      // minute, which would starve the credit and cut the connection for backpressure.
      nextTask(() => {
        if (stopped) return
        try {
          for (const event of data.batch.events as BrowserTerminalEvent[]) {
            const callbackID = connections.get(event.connection_id ?? "")
            if (callbackID !== undefined) callbacks.get(callbackID)?.(event)
            if (
              event.type === "state" &&
              ["reconnecting", "denied", "closed", "transport-error"].includes(event.state ?? "")
            )
              api.leave(event.connection_id ?? "")
          }
        } catch (error) {
          fail("callback-error", String(error))
          return
        }
        worker.postMessage({ type: "consumed", callbackID: data.callbackID, id: data.batch.id })
      })
    }
  }
  const api: BrowserTerminalAPI = {
    createIdentity: () => call("createIdentity", []),
    inspectRoot: (key) => call("inspectRoot", [key]),
    discardIdentity: (id) => {
      void call("discardIdentity", [id]).catch(() => undefined)
    },
    connect: async (identityID, config, callback) => {
      const callbackID = ++sequence
      callbacks.set(callbackID, callback)
      try {
        const result = await call<{ id?: string; error?: string; message?: string }>(
          "connect",
          [identityID, config],
          0,
          callbackID,
        )
        if (result.id) connections.set(result.id, callbackID)
        else callbacks.delete(callbackID)
        return result
      } catch (error) {
        callbacks.delete(callbackID)
        throw error
      }
    },
    sendInput: (id, data) => {
      if (data.byteLength > 1 << 20)
        return Promise.resolve({ error: "input_limit", message: "Terminal input is too large." })
      // Transfer only our own buffer: callers may still own a subarray.
      const copy = data.slice()
      return call("sendInput", [id, copy], copy.byteLength)
    },
    resize: (id, columns, rows) => call("resize", [id, columns, rows]),
    activity: (id) => call("activity", [id]),
    visible: (id, visible) => call("visible", [id, visible]),
    resync: (id) => call("resync", [id]),
    probe: (id) => call("probe", [id]),
    ack: (id, next) => call("ack", [id, next]),
    // Reads the whole file: 2 GB take longer than the default bound, which would stop the worker under every terminal.
    hashFile: (file) => call("hashFile", [file], 0, undefined, 10 * 60_000),
    packFolder: (request) => call("packFolder", [JSON.stringify(request)], 0, undefined, 2 * 60_000),
    fileRequest: (id, request) => {
      const bytes = new TextEncoder().encode(JSON.stringify(request)).byteLength
      if (bytes > 48 << 10)
        return Promise.resolve({ error: "file_limit", message: "The file request exceeds the upload limit." })
      return call("fileRequest", [id, request], bytes)
    },
    uploadFile: (id, upload, file) =>
      call("uploadFile", [id, upload, file instanceof Blob ? file : new PortFile(file)]),
    inspectorRequest: (id, payload) => {
      const bytes = new TextEncoder().encode(JSON.stringify(payload)).byteLength
      if (bytes > 48 << 10)
        return Promise.resolve({ error: "inspector_limit", message: "The inspector request is too large." })
      return call("inspectorRequest", [id, payload], bytes)
    },
    recordingControl: (id, action) => call("recordingControl", recordingArgs.control(id, action)),
    recordingRead: (id, recordingID) => call("recordingRead", recordingArgs.read(id, recordingID)),
    history: (id, before) => call("history", [id, before]),
    machineRequest: (id, payload) => call("machineRequest", [id, payload]),
    // The worker ends a range itself when the machine goes quiet; a slow link may take minutes, and this timeout would
    // stop the worker under every terminal of the page.
    machineRead: (id, payload) => call("machineRead", [id, payload], 0, undefined, 10 * 60_000),
    leave: (id) => {
      const callbackID = connections.get(id)
      connections.delete(id)
      if (callbackID !== undefined) callbacks.delete(callbackID)
      // Cleanup must remain admissible even when the command queue is full.
      if (!stopped) worker.postMessage({ type: "leave", id, callbackID })
    },
  }
  await call("ready", [])
  return api
}

export function loadBrowserTerminal(): Promise<BrowserTerminalAPI> {
  runtimePromise ??= startRuntime().catch((error: unknown) => {
    runtimePromise = undefined
    throw error
  })
  return runtimePromise
}
