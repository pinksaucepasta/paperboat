"use client"

import { LogDays } from "@/components/settings/log-days"
import { MailServer } from "@/components/settings/mail-server"
import { SetupSettings } from "@/components/settings/setup-settings"
import { useFeature } from "@/lib/api"

/** The server's settings: what changes here at once, each its own block, then what was set during setup. */
export function Server() {
  const own = useFeature("own_accounts")
  return (
    <>
      <MailServer />
      {own && <LogDays />}
      {own && <SetupSettings />}
    </>
  )
}
