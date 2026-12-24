"use client"

import { PencilSimpleIcon, TrashIcon, UploadSimpleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { toast } from "sonner"
import { machineQuery, removeMachine, updateMachine } from "@/lib/api"
import { phoneSystem, waitingFiles, type PhoneMachine } from "@/lib/phones"
import { cn } from "@/lib/utils"
import { useTimeFormat } from "@/lib/use-time-format"
import { useShellState } from "@/lib/use-shell-state"
import { DeviceIcon } from "@/components/device-icon"
import { ErrorMessage } from "@/components/error-reference"
import { SendFilesDialog } from "@/components/files/file-dialogs"
import { ConfirmAction } from "@/components/list-toolbar"
import { StatusDot, type Letters } from "@/components/status-dot"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { ListRow } from "@/components/list-table"

/**
 * A phone's actions: "Send files" where a computer offers a terminal, then what a machine's menu has that applies to
 * a phone.
 */
function usePhoneMenu(phone: PhoneMachine) {
  const [dialog, setDialog] = useShellState<"send" | "rename" | "remove" | null>(`phone-rows.tsx:${phone.id}`, null)
  const close = () => setDialog(null)
  const send = { label: "Send files…", icon: UploadSimpleIcon, onSelect: () => setDialog("send") }
  const entries: Entry[] = [
    { kind: "item", ...send },
    { kind: "separator" },
    { kind: "item", label: "Rename…", icon: PencilSimpleIcon, onSelect: () => setDialog("rename") },
    { kind: "separator" },
    { kind: "item", label: "Remove machine", icon: TrashIcon, destructive: true, onSelect: () => setDialog("remove") },
  ]
  // Mounted only while open, so each opening starts from the app's current state.
  const dialogs = (
    <>
      {dialog === "send" && <SendFilesDialog phone={phone} onClose={close} />}
      {dialog === "rename" && <RenamePhoneDialog phone={phone} onClose={close} />}
      {dialog === "remove" && <RemovePhone phone={phone} onClose={close} />}
    </>
  )
  return { send, entries, dialogs }
}

/** A phone's row of the machines table, under the same columns. */
export function PhoneRow({ phone }: { phone: PhoneMachine }) {
  const { send, entries, dialogs } = usePhoneMenu(phone)
  return (
    <RowMenus
      label={`Actions for ${phone.alias}`}
      action={{ ...send, label: `Send files to ${phone.alias}` }}
      entries={entries}
      dialogs={dialogs}
      row={(actions) => (
        <ListRow>
          <td>
            <div className="flex h-[1lh] min-w-0 items-center gap-2">
              <DeviceIcon type={phone.device_type} />
              <Link href={`/machines/${phone.id}`} className="min-w-0 font-medium after:absolute after:inset-0">
                <span className="block truncate-x trim-cap">{phone.alias}</span>
              </Link>
              <PhoneDot phone={phone} letters="mixed" className="relative z-10" />
            </div>
          </td>
          <td className="hidden text-muted-foreground md:table-cell">
            {phone.online ? "Connected" : phone.last_seen_at && <>Last seen <Time iso={phone.last_seen_at} relative /></>}
          </td>
          {/* A phone has no IP. */}
          <td className="hidden min-[1400px]:table-cell" />
          <td className="hidden text-muted-foreground xl:table-cell">
            {phone.phone.waiting_files > 0 && `${waitingFiles(phone)} waiting`}
          </td>
          <td className="hidden whitespace-nowrap lg:table-cell">
            {phone.phone.app_version && (
              <span className="block truncate font-mono text-code text-muted-foreground">{phone.phone.app_version}</span>
            )}
          </td>
          <td className="hidden truncate text-muted-foreground min-[1400px]:table-cell">{phoneSystem(phone)}</td>
          <td className="text-right">{actions}</td>
        </ListRow>
      )}
    />
  )
}

/** The dot beside a phone's name; hovering it says whether Paperboat is open on it. */
export function PhoneDot({ phone, letters, className }: { phone: PhoneMachine; letters?: Letters; className?: string }) {
  const time = useTimeFormat()
  const label = phone.online ? "Connected" : phone.last_seen_at && time.now ? `Last seen ${time.relative(phone.last_seen_at)}` : "Offline"
  return (
    <Tooltip>
      <TooltipTrigger render={<span className={cn("-m-1.5 inline-flex p-1.5", className)} />} aria-label={label}>
        <StatusDot online={phone.online} letters={letters} />
      </TooltipTrigger>
      <TooltipContent side="top">{label}</TooltipContent>
    </Tooltip>
  )
}

/** Names the phone as typed (the server trims it) and refreshes its page and every list of machines. */
export function useRenamePhone(phone: PhoneMachine, onDone: () => void) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: (alias: string) => updateMachine(phone.id, { alias }),
    onSuccess: async (renamed) => {
      queryClient.setQueryData(machineQuery(phone.id).queryKey, renamed)
      await queryClient.invalidateQueries({ queryKey: ["machines"] })
      onDone()
    },
  })
}

function RenamePhoneDialog({ phone, onClose }: { phone: PhoneMachine; onClose: () => void }) {
  const [name, setName] = useState(phone.alias)
  const final = name.trim()
  const save = useRenamePhone(phone, onClose)
  const ready = final.length > 0 && final !== phone.alias && !save.isPending
  return (
    <Dialog open onOpenChange={(open) => !open && !save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle className="truncate pr-8">Rename {phone.alias}</DialogTitle>
        </DialogHeader>
        <form
          className="flex min-w-0 flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (ready) save.mutate(final)
          }}
        >
          <Field className="gap-1.5">
            <FieldLabel htmlFor="phone-name">Name</FieldLabel>
            <Input
              id="phone-name"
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

/** Removes the phone from the account, after a confirmation: that signs it out. */
export function RemovePhone({ phone, onClose, onDone }: { phone: PhoneMachine; onClose: () => void; onDone?: () => void }) {
  const queryClient = useQueryClient()
  return (
    <ConfirmAction
      open
      onOpenChange={(open) => !open && onClose()}
      title={`Remove ${phone.alias}?`}
      description="It is signed out right away, and files waiting for it are dropped. To use it again, sign in from the app."
      action="Remove machine"
      pending="Removing…"
      mutation={{
        mutationFn: () => removeMachine(phone.id),
        onSuccess: async () => {
          toast.success(`${phone.alias} removed`)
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
