"use client"

import { PencilSimpleIcon, TrashIcon, UploadSimpleIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { removeMachine } from "@/lib/api"
import { type PhoneMachine } from "@/lib/phones"
import { useTimeFormat } from "@/lib/use-time-format"
import { useShellState } from "@/lib/use-shell-state"
import { SendFilesDialog } from "@/components/files/file-dialogs"
import { ConfirmAction } from "@/components/list-toolbar"
import { HoverTip } from "@/components/hover-tip"
import { StatusDot, type Letters } from "@/components/status-dot"
import { RowMenus, type Entry } from "@/components/row-menus"
import { EditMachineDialog } from "@/components/machine-edit"

/**
 * A phone's actions: "Send files", then what a machine's menu has that applies to a phone.
 */
function usePhoneMenu(phone: PhoneMachine) {
  const [dialog, setDialog] = useShellState<"send" | "edit" | "remove" | null>(`phone-rows.tsx:${phone.id}`, null)
  const close = () => setDialog(null)
  const entries: Entry[] = [
    { kind: "item", label: "Send files", icon: UploadSimpleIcon, onSelect: () => setDialog("send") },
    { kind: "separator" },
    { kind: "item", label: "Edit", icon: PencilSimpleIcon, onSelect: () => setDialog("edit") },
    { kind: "separator" },
    { kind: "item", label: "Remove machine", icon: TrashIcon, destructive: true, onSelect: () => setDialog("remove") },
  ]
  // Mounted only while open, so each opening starts from the app's current state.
  const dialogs = (
    <>
      {dialog === "send" && <SendFilesDialog phone={phone} onClose={close} />}
      {dialog === "edit" && <EditMachineDialog machine={phone} onClose={close} />}
      {dialog === "remove" && <RemovePhone phone={phone} onClose={close} />}
    </>
  )
  return { entries, dialogs }
}

/** A phone's row menu in the machines table, around its row. */
export function PhoneRowMenus({
  phone,
  row,
}: {
  phone: PhoneMachine
  row: (actions: React.ReactNode) => React.ReactElement
}) {
  const { entries, dialogs } = usePhoneMenu(phone)
  return <RowMenus label={`Actions for ${phone.alias}`} entries={entries} dialogs={dialogs} row={row} />
}

/** The dot beside a phone's name; hovering it says whether Paperboat is open on it. */
export function PhoneDot({
  phone,
  letters,
  className,
}: {
  phone: PhoneMachine
  letters?: Letters
  className?: string
}) {
  const time = useTimeFormat()
  const label = phone.online
    ? "Connected"
    : phone.last_seen_at && time.now
      ? `Last seen ${time.relative(phone.last_seen_at)}`
      : "Offline"
  return (
    <HoverTip
      label={label}
      trigger={<span />}
      className={className}
      content={<StatusDot online={phone.online} letters={letters} />}
    />
  )
}

/** Removes the phone from the account, after a confirmation: that signs it out. */
export function RemovePhone({
  phone,
  onClose,
  onDone,
}: {
  phone: PhoneMachine
  onClose: () => void
  onDone?: () => void
}) {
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
