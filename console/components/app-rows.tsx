"use client"

import { UploadSimpleIcon } from "@phosphor-icons/react"
import { useState } from "react"
import type { App } from "@/lib/api"
import { cn } from "@/lib/utils"
import { useTimeFormat } from "@/lib/use-time-format"
import { StatusDot } from "@/components/machine-status"
import Link from "next/link"
import { DeviceIcon } from "@/components/device-icon"
import { appIconType } from "@/components/app-page"
import { Time } from "@/components/time"
import { formatPlatform } from "@/lib/format"
import { SendToAppDialog } from "@/components/files/file-dialogs"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

/**
 * The actions of a device that is an app, from what it supports: a phone that receives files offers "Send files",
 * where a machine offers a terminal. Only what the row cannot do itself is here (a phone's row opens nothing).
 */
function useAppMenu(app: App) {
  const [dialog, setDialog] = useState(false)
  const entries: Entry[] = app.capabilities.includes("file_receive")
    ? [{ kind: "item", label: "Send files…", icon: UploadSimpleIcon, onSelect: () => setDialog(true) }]
    : []
  // Mounted only while open, so each opening starts from the app's current state.
  return { entries, dialogs: dialog && <SendToAppDialog app={app} onClose={() => setDialog(false)} /> }
}

/** A phone or TV signed in with the Paperboat app: one row of the Devices list, under the machines' columns. */
export function AppRow({ app }: { app: App }) {
  const { entries, dialogs } = useAppMenu(app)
  return (
    <RowMenus
      label={`Actions for ${app.label}`}
      entries={entries}
      dialogs={dialogs}
      row={(actions) => (
        <tr className="group relative transition-colors hover:bg-surface data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3">
          <td>
            <div className="flex h-[1lh] min-w-0 items-center gap-2">
              <DeviceIcon type={appIconType(app)} />
              <Link href={`/apps/${encodeURIComponent(app.id)}`} className="min-w-0 font-medium after:absolute after:inset-0">
                <span className="block truncate-x trim-cap">{app.label}</span>
              </Link>
              <AppDot app={app} />
            </div>
          </td>
          <td className="hidden text-muted-foreground md:table-cell">
            {app.online ? "Connected" : app.last_seen_at && <Time iso={app.last_seen_at} relative />}
          </td>
          <td className="hidden lg:table-cell" />
          <td className="hidden whitespace-nowrap text-xs text-muted-foreground lg:table-cell">
            {app.platform && formatPlatform(app.platform)}
          </td>
          <td className="text-right">{actions}</td>
        </tr>
      )}
    />
  )
}

/** The dot beside an app's name; hovering it says whether Paperboat is open on it. */
function AppDot({ app, className }: { app: App; className?: string }) {
  const time = useTimeFormat()
  const label = app.online ? "Connected" : app.last_seen_at && time.now ? `Last seen ${time.relative(app.last_seen_at)}` : "Offline"
  return (
    <Tooltip>
      <TooltipTrigger render={<span className={cn("-m-1.5 inline-flex p-1.5", className)} />} aria-label={label}>
        <StatusDot online={app.online} />
      </TooltipTrigger>
      <TooltipContent side="top">{label}</TooltipContent>
    </Tooltip>
  )
}
