import { formatPlatform } from "@/lib/format"
import type { Machine } from "@/lib/api"

/** A phone signed in with the Paperboat app: a machine that receives files and hosts nothing. */
export type PhoneMachine = Machine & { phone: NonNullable<Machine["phone"]> }

export const isPhone = (machine: Machine): machine is PhoneMachine => Boolean(machine.phone)

/** "Android 16": the phone's system, without the version until the app has reported it. */
export const phoneSystem = ({ platform, phone }: PhoneMachine) =>
  [platform && formatPlatform(platform), phone.os_version].filter(Boolean).join(" ")

/** "3 files": what machines hold until the phone collects it. */
export const waitingFiles = ({ phone }: PhoneMachine) =>
  `${phone.waiting_files} ${phone.waiting_files === 1 ? "file" : "files"}`
