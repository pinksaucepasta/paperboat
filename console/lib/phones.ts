import { formatPlatform } from "@/lib/format"
import type { Machine } from "@/lib/api"

/** A machine running the Paperboat app: it receives files and hosts nothing. */
export type PhoneMachine = Machine & { app: NonNullable<Machine["app"]> }

export const isPhone = (machine: Machine): machine is PhoneMachine => Boolean(machine.app)

/** "Android 16": the app machine's OS, without the version until the app has reported it. */
export const phoneSystem = ({ platform, app }: PhoneMachine) =>
  [platform && formatPlatform(platform), app.os_version].filter(Boolean).join(" ")

/** "3 files": what machines hold until the app collects them. */
export const waitingFiles = ({ app }: PhoneMachine) =>
  `${app.waiting_files} ${app.waiting_files === 1 ? "file" : "files"}`
