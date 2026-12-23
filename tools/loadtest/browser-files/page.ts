// The page of browser-files.sh: the console's own code for a terminal, an upload and an Inbox download, timed.
import { sendInboxFile } from "../../../console/lib/files"
import { inboxDownload, pipedInboxFile } from "../../../console/lib/inbox-download"
import { loadBrowserTerminal, type BrowserTerminalEvent } from "../../../console/lib/terminal/browser-terminal-wasm"
import { FilePasteUploader } from "../../../console/lib/terminal/file-paste"
import { connectWhenReady, lastingConnection, type Ticket } from "../../../console/lib/terminal/inbox-upload"
import { machineChannels } from "../../../console/lib/terminal/machine-channel"

const control = new URLSearchParams(location.search).get("control")
const get = async (path: string) => (await fetch(`http://${control}${path}`)).json()

type Terminal = { id: string; echo: () => Promise<number> }

async function terminal(): Promise<Terminal> {
  const browser = await loadBrowserTerminal()
  let echoed: (() => void) | undefined
  // The server names the shell before the ticket; here the ticket makes the shell, so its session is filled in on the way.
  const session = { id: "pending", machineId: "machine_drain" }
  const id = await connectWhenReady(browser, {
    session,
    fetchTicket: async (key) => {
      const ticket = (await get(`/ticket?key=${encodeURIComponent(key)}`)) as Ticket & { session_id: string }
      session.id = ticket.session_id
      return ticket
    },
    ready: (event: BrowserTerminalEvent) => {
      if (event.type === "output") {
        echoed?.()
        if (event.connection_id && event.next_sequence) void browser.ack(event.connection_id, event.next_sequence)
      }
      return event.type === "attached"
    },
  })
  if (!id) throw new Error("no terminal")
  return {
    id,
    echo: async () => {
      const started = performance.now()
      const answer = new Promise<void>((resolve, reject) => {
        echoed = resolve
        setTimeout(() => reject(new Error("a key had no echo for 30 s")), 30_000)
      })
      await browser.sendInput(id, new TextEncoder().encode("a"))
      await answer
      return performance.now() - started
    },
  }
}

/** Types every 200 ms until stopped; resolves with the echoes in ms. */
function typing(on: Terminal) {
  let stopped = false
  const done = (async () => {
    const echoes: number[] = []
    while (!stopped) {
      echoes.push(await on.echo())
      await new Promise((resolve) => setTimeout(resolve, 200))
    }
    return echoes.sort((a, b) => a - b)
  })()
  return () => ((stopped = true), done)
}

const summary = (echoes: number[]) => {
  const at = (q: number) => Math.round(echoes[Math.min(echoes.length - 1, Math.floor(echoes.length * q))])
  return { n: echoes.length, median: at(0.5), p95: at(0.95), max: at(1) }
}

function testFile(size: number) {
  const part = crypto.getRandomValues(new Uint8Array(65536))
  const parts = Array.from({ length: Math.ceil(size / part.length) }, () => part)
  return new File([new Blob(parts).slice(0, size)], `upload-${size}.bin`)
}

const channels = () =>
  machineChannels({
    load: loadBrowserTerminal,
    connect: async (browser, machineId, _, closed) => {
      const connected = await connectWhenReady<"machine">(browser, {
        session: { machineId },
        fetchTicket: (key) => get(`/ticket?kind=machine&key=${encodeURIComponent(key)}`),
        ready: (event) => event.type === "state" && event.state === "connected",
        onClosed: closed,
      })
      if (!connected) throw new Error("no channel")
      return connected
    },
  })

const pages = {
  async idle(ms: number) {
    const stop = typing(await terminal())
    await new Promise((resolve) => setTimeout(resolve, ms))
    return { echo: summary(await stop()) }
  },
  /** Sends one file; stops after limit ms and reports the rate so far. */
  async upload(size: number, limit: number) {
    const browser = await loadBrowserTerminal()
    const [own, other] = [await terminal(), await terminal()]
    const stops = [typing(own), typing(other)]
    let hashed = 0
    let sent = 0
    const started = performance.now()
    const uploader = new FilePasteUploader(
      () => ({ api: browser, connectionID: own.id }),
      (progress) => {
        if (progress?.phase !== "uploading") return
        hashed ||= performance.now()
        sent = progress.transferredBytes
      },
    )
    let rate = 0
    const timer = setTimeout(() => {
      rate = sent / (performance.now() - hashed)
      void uploader.cancel()
    }, limit)
    const failed = await uploader.upload([testFile(size)]).then(
      () => undefined,
      (error) => String(error),
    )
    clearTimeout(timer)
    const took = performance.now() - started
    const [echo, otherEcho] = await Promise.all(stops.map((stop) => stop()))
    browser.leave(own.id)
    browser.leave(other.id)
    return {
      seconds: rate ? (hashed - started) / 1000 + size / rate / 1000 : took / 1000,
      extrapolated: rate > 0,
      failed: rate ? undefined : failed,
      hashSeconds: (hashed - started) / 1000,
      echo: summary(echo),
      otherTerminalEcho: summary(otherEcho),
    }
  },
  /** Sends one file over a line that is cut meanwhile. */
  async cut(size: number) {
    const browser = await loadBrowserTerminal()
    const session = { id: "pending", machineId: "machine_drain" }
    let connections = 0
    const connection = await lastingConnection(browser, {
      session,
      fetchTicket: async (key) => {
        const again = session.id === "pending" ? "" : `&session=${session.id}`
        const ticket = (await get(`/ticket?key=${encodeURIComponent(key)}${again}`)) as Ticket & { session_id: string }
        session.id = ticket.session_id
        connections++
        return ticket
      },
      ready: (event) => event.type === "attached",
    })
    const started = performance.now()
    const uploader = new FilePasteUploader(() => ({ api: browser, connectionID: connection!.current() }), () => undefined)
    const failed = await uploader.upload([testFile(size)]).then(
      () => undefined,
      (error) => String(error),
    )
    connection?.stop()
    return { seconds: (performance.now() - started) / 1000, connections, failed }
  },
  /** Send to: from one Inbox to another through this page, as when the machine isn't signed in as the person. */
  async pipe(size: number, limit: number) {
    const { id } = await get(`/file?size=${size}`)
    const browser = await loadBrowserTerminal()
    const [from, own, other] = [channels(), await terminal(), await terminal()]
    const stop = typing(other)
    let fraction = 0
    let begun = 0
    let memory = 0
    const started = performance.now()
    const send = sendInboxFile(
      { id: "machine_drain", alias: "a" },
      "personal",
      { id, name: "download.bin", size, received_at: "" },
      { id: "machine_drain", label: "b" },
      (update) => {
        if (update.by === "page") begun ||= performance.now()
        fraction = update.fraction
        memory = Math.max(memory, (performance as unknown as { memory: { usedJSHeapSize: number } }).memory.usedJSHeapSize)
      },
      {
        request: from.request,
        piped: (source) => pipedInboxFile(source, { read: from.read, wait: (ms) => new Promise((resolve) => setTimeout(resolve, ms)) }),
        upload: (_machine, _workspace, files, onProgress) => {
          const uploader = new FilePasteUploader(() => ({ api: browser, connectionID: own.id }), (progress) => progress && onProgress({ ...progress, filesDone: 0 }))
          return { done: uploader.upload(files).then(() => uploader.receipts), cancel: () => void uploader.cancel() }
        },
        wait: (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
      },
    )
    let rate = 0
    const timer = setTimeout(() => {
      rate = (fraction * size) / (performance.now() - begun)
      send.cancel()
    }, limit)
    const failed = await send.done.then(() => undefined, String)
    clearTimeout(timer)
    const took = (performance.now() - started) / 1000
    const echo = summary(await stop())
    for (const { id } of [own, other]) browser.leave(id) // a page has room for 16 connections
    return { seconds: rate ? (begun - started) / 1000 + size / rate / 1000 : took, extrapolated: rate > 0, failed: rate ? undefined : failed, heapMB: Math.round(memory / 1e6), otherTerminalEcho: echo }
  },
  async download(size: number, limit: number) {
    const { id } = await get(`/file?size=${size}`)
    const own = await terminal()
    const stop = typing(own)
    const started = performance.now()
    let received = 0
    let rate = 0
    const parts: Uint8Array<ArrayBuffer>[] = []
    const download = inboxDownload({ machineId: "machine_drain", workspace: "personal", file: { id, name: "download.bin", size } }, (bytes) => (received = bytes), {
      read: channels().read,
      sink: async () => ({ write: async (data) => void parts.push(data), finish: async () => new Blob(parts), discard: async () => void (parts.length = 0) }),
      wait: (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
    })
    const timer = setTimeout(() => {
      rate = received / (performance.now() - started)
      download.cancel()
    }, limit)
    const failed = await download.run().then(
      ({ blob }) => (blob.size === size ? undefined : "short file"),
      (error) => String(error),
    )
    clearTimeout(timer)
    const took = performance.now() - started
    const echo = summary(await stop())
    ;(await loadBrowserTerminal()).leave(own.id)
    return { seconds: rate ? size / rate / 1000 : took / 1000, extrapolated: rate > 0, failed: rate ? undefined : failed, echo }
  },
}
Object.assign(window, { pages })
