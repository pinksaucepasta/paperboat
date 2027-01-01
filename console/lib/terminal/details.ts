import { skipToken, useQuery, useQueryClient } from "@tanstack/react-query"
import { useEffect } from "react"
import { api, type Data } from "@/lib/api"
import { machines, type MachineChannels } from "@/lib/terminal/machine-channel"
import { terminalKeys } from "@/lib/terminal/queries"
import type { HostParticipant, TerminalSession } from "@/lib/terminal/use-terminal-connection"

/**
 * What a terminal shows (its title, folder and program) and who is attached. Only its machine knows: a list asks each
 * machine over the page's encrypted channel, an open terminal is told on its own stream. The server signs which
 * terminals a page may ask about and never sees the answer.
 */
export type TerminalDetails = {
  title: string
  /** Where the shell is now, else where it started. */
  folder: string
  foreground_process: string
  /** What its program says about its work; missing when it says nothing. */
  status?: ProgramStatus
  /** Missing when this account may not know who is attached. */
  participants?: HostParticipant[]
}

/** The words for what a program says (shared/terminaldetails Status). */
export const statusWords = { working: "Working", needs_you: "Needs you", done: "Done", failed: "Failed" } as const
export type ProgramStatus = { state: keyof typeof statusWords; message: string }

function statusOf(said: unknown): ProgramStatus | undefined {
  const { state, message } = (said ?? {}) as { state?: unknown; message?: unknown }
  if (typeof state !== "string" || !Object.hasOwn(statusWords, state)) return undefined
  return { state: state as ProgramStatus["state"], message: clean(message, 256) }
}

/** By terminal; `null` is a machine that did not answer. A terminal that is not in it has not been asked yet. */
export type Told = Record<string, TerminalDetails | null>

/**
 * What a terminal is called on screen, as in the app (terminalLabel in mobile/lib/core/models.dart): the name a person
 * gave it, else the title its program set, else the program and its folder, else the name it was given.
 */
export function terminalLabel(terminal: { name: string; named?: boolean }, shows?: TerminalDetails | null) {
  if (terminal.named || !shows) return terminal.name
  if (shows.title) return shows.title
  if (!shows.foreground_process) return terminal.name
  const folder = shows.folder.split(/[/\\]/).filter(Boolean).at(-1) ?? shows.folder
  return [shows.foreground_process, folder].filter(Boolean).join(" · ")
}

/** Programs choose these texts: no control or text-direction characters, and a bounded length. */
export const clean = (value: unknown, max: number) =>
  typeof value === "string" ? [...value.replace(/[\p{Cc}\p{Bidi_Control}]/gu, "")].slice(0, max).join("").trim() : ""

export function detailsOf(answer: Record<string, unknown>): TerminalDetails {
  const status = statusOf(answer.status)
  return {
    title: clean(answer.title, 128),
    folder: clean(answer.current_directory, 1024) || clean(answer.started_in, 1024),
    foreground_process: clean(answer.foreground_process, 128),
    ...(status && { status }),
    ...(Array.isArray(answer.participants) && { participants: answer.participants as HostParticipant[] }),
  }
}

type Grant = Data<"/v1/terminal-sessions/details", "post">["grants"][number]

/** Asks the machines of `ids`, one connection each and a few at a time, and passes on each answer as it comes. */
export async function readTerminalDetails(
  ids: string[],
  workspace: string,
  tell: (told: Told) => void,
  steps: { grants: (ids: string[]) => Promise<Grant[]>; request: MachineChannels["request"] } = {
    grants: async (session_ids) =>
      (
        await api<{ grants: Grant[] }>("terminal-sessions/details", {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({ session_ids }),
        })
      ).grants,
    request: machines.request,
  },
) {
  const waiting = new Set(ids)
  const giveUp = () => waiting.size && tell(Object.fromEntries([...waiting].map((id) => [id, null])))
  const late = setTimeout(giveUp, patienceMs)
  try {
    await Promise.all(
      (await steps.grants(ids)).map(async (grant) => {
        const answer = await steps
          .request<{ sessions?: Record<string, unknown>[] }>(grant.machine_id, workspace, {
            action: "terminal-details",
            session_ids: grant.session_ids,
            grant: grant.credential,
          })
          .catch(() => undefined)
        const told: Told = {}
        for (const session of answer?.sessions ?? []) {
          const id = String(session.session_id)
          if (grant.session_ids.includes(id) && waiting.delete(id)) told[id] = detailsOf(session)
        }
        if (Object.keys(told).length) tell(told)
      }),
    )
  } finally {
    clearTimeout(late)
    giveUp()
  }
}

/** What the machines of a page of terminals say about them, kept fresh while the page is looked at. */
export function useTerminalDetails(sessions: TerminalSession[], workspace: string): Told {
  const queryClient = useQueryClient()
  const open = sessions.filter((session) => session.state === "running" && session.desired_state === "open")
  const ids = open.map((session) => session.id)
  useQuery({
    queryKey: [...terminalKeys.details, workspace, ids],
    queryFn: async () => {
      await readTerminalDetails(ids, workspace, (told) =>
        queryClient.setQueryData<Told>(terminalKeys.details, (before) => ({ ...before, ...told })),
      )
      return null
    },
    enabled: ids.length > 0,
    // Up to six machines keep their connection between refreshes (machine-channel.ts); more would open one each time.
    refetchInterval: new Set(open.map((session) => session.target.machine_id)).size > 6 ? 60_000 : 15_000,
  })
  return useTold()
}

/** The same of all terminals that said something on this page. */
export const useTold = () => useQuery<Told>({ queryKey: terminalKeys.details, queryFn: skipToken }).data ?? nothing

/** How long a page keeps the place of what a terminal said the last time, until it says it again. */
export const patienceMs = 5_000

const states = Object.keys(statusWords) as ProgramStatus["state"][]

/** How a tab looked: the width of what it was called, its program's state, and whether there was room for the word. */
export type TabLook = { width: number; state?: ProgramStatus["state"]; word: boolean }

/** A tab's look as one number (0 for a tab with nothing of its machine's), and back. */
export const lookNumber = ({ width, state, word }: TabLook) =>
  Math.round(width) * 10 + (state ? states.indexOf(state) + (word ? 1 : 6) : 0)
export const lookOf = (number: number): TabLook | undefined =>
  number > 0
    ? {
        width: Math.floor(number / 10),
        state: states[((number % 10) - 1) % 5],
        word: number % 10 > 0 && number % 10 < 5,
      }
    : undefined

/** What one terminal shows, from a list's reading or, live, from its own open page (`usePublishedDetails`). */
export const useShown = (id: string) =>
  useQuery({ queryKey: terminalKeys.details, queryFn: skipToken, select: (told: Told) => told[id] }).data

/** An open terminal hears its title, folder and program on its own stream: every place that names it follows. */
export function usePublishedDetails(id: string, title: string, details: TerminalDetails | null) {
  const queryClient = useQueryClient()
  useEffect(() => {
    if (!id || (!title && !details)) return
    const shows = { folder: "", foreground_process: "", ...details, title: clean(title, 128) || details?.title || "" }
    queryClient.setQueryData<Told>(terminalKeys.details, (before) => ({ ...before, [id]: shows }))
  }, [queryClient, id, title, details])
}
const nothing: Told = {}
