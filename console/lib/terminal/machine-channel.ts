import { ApiError } from "@/lib/api"
import {
  loadBrowserTerminal,
  type BrowserTerminalAPI,
  type InboxRange,
  type MachineRequest,
} from "@/lib/terminal/browser-terminal-wasm"
import { connectWhenReady, fetchBrowserTicket } from "@/lib/terminal/inbox-upload"

/**
 * The page's end-to-end encrypted channel to a machine (shared/machinechannel): what the machine alone answers, read
 * by the browser from the machine itself. The server checks access and issues the ticket; it and the edge carry only
 * ciphertext. One connection per machine, shared by everything on the page that asks, kept a while after the last
 * request and bounded over all machines.
 */

/** Longer than the page's 30-second refreshes, so a page left open keeps one connection instead of reconnecting. */
const idleMs = 45_000
/** Machines a page talks to at once; the worker allows 64 connections, which its terminals share. */
const maxOpen = 6

type Channel = { connection: Promise<string>; users: number; idle?: ReturnType<typeof setTimeout> }

/** The connection ended under the request: a request that changes nothing may simply be asked again. */
export class ChannelClosed extends Error {}

type Answer = { error?: string; message?: string }

function checked<T extends Answer>(answer: T): T {
  if (!answer.error) return answer
  const message = answer.message ?? "The machine could not answer."
  if (["connection_closed", "request_timeout"].includes(answer.error)) throw new ChannelClosed(message)
  throw new ApiError(0, answer.error, message)
}

/** `connect` opens one machine's connection and calls `closed` when it ends. */
export function machineChannels(steps: {
  load: () => Promise<BrowserTerminalAPI>
  connect: (browser: BrowserTerminalAPI, machineId: string, workspace: string, closed: () => void) => Promise<string>
}) {
  const channels = new Map<string, Channel>()
  const waiting: (() => void)[] = []

  const drop = (machineId: string, channel: Channel) => {
    if (channels.get(machineId) !== channel) return
    channels.delete(machineId)
    clearTimeout(channel.idle)
    void channel.connection.then(async (id) => (await steps.load()).leave(id)).catch(() => undefined)
    waiting.shift()?.()
  }

  const take = async (machineId: string, workspace: string): Promise<Channel> => {
    for (;;) {
      const open = channels.get(machineId)
      if (open) return open
      if (channels.size < maxOpen) break
      // Room comes from the connection longest unused, else from the next one that ends.
      const [idle] = [...channels].filter(([, channel]) => channel.users === 0)
      if (idle) drop(...idle)
      else await new Promise<void>((resolve) => waiting.push(resolve))
    }
    const channel: Channel = { users: 0, connection: Promise.resolve("") }
    channel.connection = steps
      .load()
      .then((browser) => steps.connect(browser, machineId, workspace, () => drop(machineId, channel)))
    channels.set(machineId, channel)
    channel.connection.catch(() => drop(machineId, channel))
    return channel
  }

  /** Runs `use` on the machine's connection, opening it when there is none. */
  async function on<T>(
    machineId: string,
    workspace: string,
    run: (browser: BrowserTerminalAPI, connection: string) => Promise<T>,
  ): Promise<T> {
    const channel = await take(machineId, workspace)
    channel.users++
    clearTimeout(channel.idle)
    try {
      const connection = await channel.connection
      return await run(await steps.load(), connection)
    } catch (error) {
      if (error instanceof ChannelClosed) drop(machineId, channel)
      throw error
    } finally {
      if (--channel.users === 0 && channels.get(machineId) === channel) {
        channel.idle = setTimeout(() => drop(machineId, channel), idleMs)
        waiting.shift()?.()
      }
    }
  }

  return {
    /** One request; when its connection turns out to be gone it is asked once more on a new one. */
    async request<T>(machineId: string, workspace: string, payload: MachineRequest): Promise<T> {
      const ask = () =>
        on(
          machineId,
          workspace,
          async (browser, connection) => checked(await browser.machineRequest(connection, payload)).result as T,
        )
      return ask().catch((error) => {
        if (error instanceof ChannelClosed) return ask()
        throw error
      })
    },
    /** One range of an Inbox file. A lost connection is the caller's to resume. */
    read: (
      machineId: string,
      workspace: string,
      payload: Omit<MachineRequest, "action">,
    ): Promise<{ range: InboxRange; data: Uint8Array<ArrayBuffer> }> =>
      on(machineId, workspace, async (browser, connection) => {
        const { result, data } = checked(await browser.machineRead(connection, { ...payload, action: "inbox-read" }))
        if (!result || !data || data.byteLength !== result.length)
          throw new Error("The machine returned an invalid answer.")
        return { range: result, data }
      }),
  }
}

export type MachineChannels = ReturnType<typeof machineChannels>

export const machines: MachineChannels = machineChannels({
  load: loadBrowserTerminal,
  connect: async (browser, machineId, workspace, closed) => {
    const id = await connectWhenReady<"machine">(browser, {
      session: { machineId },
      fetchTicket: (key) =>
        fetchBrowserTicket(
          `machines/${encodeURIComponent(machineId)}/browser-ticket?${new URLSearchParams({ workspace })}`,
          key,
        ),
      ready: (event) => event.type === "state" && event.state === "connected",
      onClosed: closed,
    })
    if (!id) throw new ChannelClosed("The connection to the machine was lost.")
    return id
  },
})
