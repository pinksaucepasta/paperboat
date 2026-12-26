import { formatPlatform } from "@/lib/format"
import type { Machine } from "@/lib/api"
import { presenceInterval } from "@/lib/presence"

/** A machine running the Paperboat app: it receives files and hosts nothing. */
export type PhoneMachine = Machine & { app: NonNullable<Machine["app"]> }

export const isPhone = (machine: Machine): machine is PhoneMachine => Boolean(machine.app)

/** "Android 16": the app machine's OS, without the version until the app has reported it. */
export const phoneSystem = ({ platform, app }: PhoneMachine) =>
  [platform && formatPlatform(platform), app.os_version].filter(Boolean).join(" ")

/** "3 files": what machines hold until the app collects them. */
export const waitingFiles = ({ app }: PhoneMachine) =>
  `${app.waiting_files} ${app.waiting_files === 1 ? "file" : "files"}`

/** What a send to a phone waits for, one line, as `pb` and the app say it. */
export function phoneSendWords(
  { alias, online }: Pick<PhoneMachine, "alias" | "online">,
  send: PhoneMachine["app"]["waiting"][number],
) {
  if (!send.machine_online) return `Waiting for ${send.machine_name} to come online`
  return send.overdue || !online ? `Waiting for ${alias}` : `Sending to ${alias}`
}

/** Nothing tells of a send being collected, so while one waits the phones are read often: its row goes by itself. */
export const phonesInterval = (query: Parameters<typeof presenceInterval>[0]) =>
  (query.state.data as { items?: Machine[] } | undefined)?.items?.some(({ app }) => app?.waiting.length)
    ? 3_000
    : presenceInterval(query)
