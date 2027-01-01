"use client"

import { Analytics } from "@/components/settings/analytics"
import { Backups } from "@/components/settings/backups"
import { FileStorage } from "@/components/settings/file-storage"
import { Links } from "@/components/settings/links"
import { LogDays } from "@/components/settings/log-days"
import { MailServer } from "@/components/settings/mail-server"
import { SetupSettings } from "@/components/settings/setup-settings"
import { useFeature } from "@/lib/api"

/** The server's settings: what changes here at once, each its own block, then what was set during setup. */
export function Server() {
  const own = useFeature("own_accounts")
  // Only pbh writes the settings file that "Set during setup" reads.
  const pbh = useFeature("pbh")
  return (
    <>
      <MailServer />
      <Links />
      <Analytics />
      <FileStorage />
      <Backups />
      {own && <LogDays />}
      {own && pbh && <SetupSettings />}
    </>
  )
}
