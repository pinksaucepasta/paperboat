"use client"

import {
  CoffeeIcon,
  CopyIcon,
  PencilSimpleIcon,
  TerminalIcon,
  TrashIcon,
  UploadSimpleIcon,
} from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { api, idempotencyKey, useWorkspace, type Machine } from "@/lib/api"
import { canHostTerminal, openNewTerminal } from "@/components/terminal/new-terminal"
import { useMachineHostnames } from "@/lib/machine-domains"
import { SendFilesDialog } from "@/components/files/file-dialogs"
import { EditMachineDialog } from "@/components/machine-edit"
import { RemoveMachineDialog } from "@/components/machine-remove"
import { RowMenus, type Entry } from "@/components/row-menus"
import { copyWithToast } from "@/lib/clipboard"
import { phoneAddress } from "@/lib/machine-addresses"
import { isPhone } from "@/lib/phones"
import { useShellState } from "@/lib/use-shell-state"
import { errorToastOf } from "@/components/error-reference"

/** Keep awake and Allow sleep are one availability setting; this switches between them. */
export function useKeepAwake(machine: Machine) {
  const queryClient = useQueryClient()
  const mutation = useMutation({
    mutationFn: (mode: "keep_awake" | "allow_sleep") =>
      api(`machines/${encodeURIComponent(machine.id)}/availability-policy`, {
        method: "PUT",
        headers: { "content-type": "application/json", "idempotency-key": idempotencyKey() },
        body: JSON.stringify({ mode, expected_version: machine.availability?.desired_version ?? 0 }),
      }),
    onSuccess: (_, mode) => {
      toast.success(mode === "keep_awake" ? `${machine.alias} stays awake` : `${machine.alias} may sleep`)
      return queryClient.invalidateQueries({ queryKey: ["machines"] })
    },
    onError: (error) => errorToastOf(error),
  })
  return {
    isPending: mutation.isPending,
    set: (on: boolean) => mutation.mutate(on ? "keep_awake" : "allow_sleep"),
  }
}

/**
 * A machine's menu: only what its row cannot do itself (opening and tabs live on the row);
 * copying the address and IP is here too, so right-clicking anywhere on the row reaches them. Defined once, shown both as the "…" menu and on
 * right-click, sharing the same dialogs. A phone hosts nothing: it has "Send files" in place of what a computer's starts
 * with, and no Keep awake.
 */
function useMachineMenu(machine: Machine) {
  const [dialog, setDialog] = useShellState<"send" | "edit" | "remove" | null>(
    `machine-actions.tsx:${machine.id}`,
    null,
  )
  const app = isPhone(machine) ? machine : undefined

  const availability = useKeepAwake(machine)
  const workspace = useWorkspace()

  const copy = (value: string, what: string) => () => void copyWithToast(value, what)
  const [hostname] = useMachineHostnames(machine.alias)
  const phone = phoneAddress(machine.assigned_ip)

  const computer: Entry[] = [
    {
      kind: "item",
      label: "New terminal",
      icon: TerminalIcon,
      disabled: !canHostTerminal(machine),
      onSelect: () => openNewTerminal(machine, workspace?.id ?? "personal"),
    },
    { kind: "separator" },
    ...(hostname
      ? [{ kind: "item" as const, label: "Copy address", icon: CopyIcon, onSelect: copy(hostname, "Address") }]
      : []),
    ...(machine.assigned_ip
      ? [
          {
            kind: "item" as const,
            label: "Copy computer IP",
            icon: CopyIcon,
            onSelect: copy(machine.assigned_ip, "Computer IP"),
          },
        ]
      : []),
    ...(phone
      ? [{ kind: "item" as const, label: "Copy App IP", icon: CopyIcon, onSelect: copy(phone, "App IP") }]
      : []),
    ...(machine.reach
      ? []
      : [
          {
            kind: "item" as const,
            label: "Copy SSH command",
            icon: CopyIcon,
            onSelect: copy(`pb ssh ${machine.alias}`, "SSH command"),
          },
        ]),
  ]
  const entries: Entry[] = app
    ? [{ kind: "item", label: "Send files", icon: UploadSimpleIcon, onSelect: () => setDialog("send") }]
    : computer
  if (machine.can_maintain) {
    entries.push(
      { kind: "separator" },
      { kind: "item", label: "Edit", icon: PencilSimpleIcon, onSelect: () => setDialog("edit") },
    )
    if (machine.availability && !app) {
      entries.push({
        kind: "check",
        label: "Keep awake",
        icon: CoffeeIcon,
        checked: machine.availability.desired_mode === "keep_awake",
        disabled: availability.isPending,
        onChange: availability.set,
      })
    }
  }
  if (machine.can_manage) {
    entries.push(
      { kind: "separator" },
      {
        kind: "item",
        label: "Remove machine",
        icon: TrashIcon,
        destructive: true,
        onSelect: () => setDialog("remove"),
      },
    )
  }

  // Mounted only while open, so each opening starts from the machine's current values.
  const dialogs = (
    <>
      {dialog === "send" && app && <SendFilesDialog phone={app} onClose={() => setDialog(null)} />}
      {dialog === "edit" && <EditMachineDialog machine={machine} onClose={() => setDialog(null)} />}
      {dialog === "remove" && <RemoveMachineDialog machine={machine} onClose={() => setDialog(null)} />}
    </>
  )
  return { entries, dialogs }
}

/**
 * Wraps a machine's table row: right-clicking anywhere on it opens the machine's menu, and the
 * row receives the "…" button that opens the same menu.
 */
export function MachineRowMenus({
  machine,
  row,
}: {
  machine: Machine
  row: (actions: React.ReactNode) => React.ReactElement
}) {
  const { entries, dialogs } = useMachineMenu(machine)
  return <RowMenus label={`Actions for ${machine.alias}`} entries={entries} dialogs={dialogs} row={row} />
}
