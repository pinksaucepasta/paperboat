"use client"

import { PencilSimpleIcon, SignOutIcon, UploadSimpleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { toast } from "sonner"
import type { App } from "@/lib/api"
import { appQuery, appSystem, renameApp, waitingFiles } from "@/lib/apps"
import { signOutCliSession } from "@/lib/cli-sessions"
import { cn } from "@/lib/utils"
import { useTimeFormat } from "@/lib/use-time-format"
import { useShellState } from "@/lib/use-shell-state"
import { DeviceIcon, appIconType } from "@/components/device-icon"
import { ErrorMessage } from "@/components/error-reference"
import { SendFilesDialog } from "@/components/files/file-dialogs"
import { ConfirmAction } from "@/components/list-toolbar"
import { StatusDot, type Letters } from "@/components/machine-status"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

/**
 * The actions of a device that is an app, from what it supports: a phone that receives files offers "Send files" where
 * a machine offers a terminal, then what a machine's menu has that applies to a phone.
 */
function useAppMenu(app: App) {
  const [dialog, setDialog] = useShellState<"send" | "rename" | "signOut" | null>(`app-rows.tsx:${app.id}`, null)
  const close = () => setDialog(null)
  const send = app.capabilities.includes("file_receive")
    ? { label: "Send files…", icon: UploadSimpleIcon, onSelect: () => setDialog("send") }
    : undefined
  const entries: Entry[] = [
    ...(send ? ([{ kind: "item", ...send }, { kind: "separator" }] satisfies Entry[]) : []),
    { kind: "item", label: "Rename…", icon: PencilSimpleIcon, onSelect: () => setDialog("rename") },
    { kind: "separator" },
    { kind: "item", label: "Sign out", icon: SignOutIcon, destructive: true, onSelect: () => setDialog("signOut") },
  ]
  // Mounted only while open, so each opening starts from the app's current state.
  const dialogs = (
    <>
      {dialog === "send" && <SendFilesDialog app={app} onClose={close} />}
      {dialog === "rename" && <RenameAppDialog app={app} onClose={close} />}
      {dialog === "signOut" && <SignOutApp app={app} onClose={close} />}
    </>
  )
  return { send, entries, dialogs }
}

/** A phone or TV signed in with the Paperboat app: one row of the Devices list, under the machines' columns. */
export function AppRow({ app }: { app: App }) {
  const { send, entries, dialogs } = useAppMenu(app)
  return (
    <RowMenus
      label={`Actions for ${app.label}`}
      action={send && { ...send, label: `Send files to ${app.label}` }}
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
              <AppDot app={app} letters="mixed" className="relative z-10" />
            </div>
          </td>
          <td className="hidden text-muted-foreground md:table-cell">
            {app.online ? "Connected" : app.last_seen_at && <>Last seen <Time iso={app.last_seen_at} relative /></>}
          </td>
          <td className="hidden text-muted-foreground lg:table-cell">
            {app.waiting_files > 0 && `${waitingFiles(app)} waiting`}
          </td>
          <td className="hidden whitespace-nowrap lg:table-cell">
            {app.app_version && (
              <span className="block truncate font-mono text-code text-muted-foreground">{app.app_version}</span>
            )}
            <span className="text-xs text-muted-foreground">{appSystem(app)}</span>
          </td>
          <td className="text-right">{actions}</td>
        </tr>
      )}
    />
  )
}

/** The dot beside an app's name; hovering it says whether Paperboat is open on it. */
export function AppDot({ app, letters, className }: { app: App; letters?: Letters; className?: string }) {
  const time = useTimeFormat()
  const label = app.online ? "Connected" : app.last_seen_at && time.now ? `Last seen ${time.relative(app.last_seen_at)}` : "Offline"
  return (
    <Tooltip>
      <TooltipTrigger render={<span className={cn("-m-1.5 inline-flex p-1.5", className)} />} aria-label={label}>
        <StatusDot online={app.online} letters={letters} />
      </TooltipTrigger>
      <TooltipContent side="top">{label}</TooltipContent>
    </Tooltip>
  )
}

/** Names the app and refreshes its page and every list of devices. */
export function useRenameApp(app: App, onDone: () => void) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (label: string) => renameApp(app.id, label),
    onSuccess: async (renamed) => {
      queryClient.setQueryData(appQuery(app.id).queryKey, renamed)
      await queryClient.invalidateQueries({ queryKey: ["machines"] })
      onDone()
    },
  })
}

function RenameAppDialog({ app, onClose }: { app: App; onClose: () => void }) {
  const [name, setName] = useState(app.label)
  const final = name.trim()
  const save = useRenameApp(app, onClose)
  const ready = final.length > 0 && final !== app.label && !save.isPending
  return (
    <Dialog open onOpenChange={(open) => !open && !save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle className="truncate pr-8">Rename {app.label}</DialogTitle>
        </DialogHeader>
        <form
          className="flex min-w-0 flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (ready) save.mutate(final)
          }}
        >
          <Field className="gap-1.5">
            <FieldLabel htmlFor="app-name">Name</FieldLabel>
            <Input
              id="app-name"
              autoFocus
              maxLength={120}
              value={name}
              onChange={(event) => {
                save.reset()
                setName(event.target.value)
              }}
              autoComplete="off"
              spellCheck={false}
            />
          </Field>
          {save.isError && (
            <p className="text-sm text-destructive">
              <ErrorMessage error={save.error} />
            </p>
          )}
          <DialogFooter>
            <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={save.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!ready}>
              {save.isPending ? "Saving…" : "Rename"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

/** Signs the device out, after a confirmation. */
export function SignOutApp({ app, onClose, onDone }: { app: App; onClose: () => void; onDone?: () => void }) {
  const queryClient = useQueryClient()
  return (
    <ConfirmAction
      open
      onOpenChange={(open) => !open && onClose()}
      title={`Sign out ${app.label}?`}
      description="It loses access right away. Sign in again from the app to use it."
      action="Sign out"
      pending="Signing out…"
      mutation={{
        mutationFn: () => signOutCliSession(app.id),
        onSuccess: async () => {
          toast.success(`${app.label} signed out`)
          onDone?.()
          await Promise.all([
            queryClient.invalidateQueries({ queryKey: ["machines"] }),
            queryClient.invalidateQueries({ queryKey: ["cli-client-sessions"] }),
          ])
        },
      }}
    />
  )
}
