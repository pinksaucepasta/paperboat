"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { frontDeskQuery, saveFrontDesk, validPort, type FrontDesk as Desk } from "@/lib/services"
import { Choice } from "@/components/choice"
import { errorToastOf } from "@/components/error-reference"
import { EditPencil, InPlaceButtons, inPlaceInput } from "@/components/in-place"
import { InfoTip } from "@/components/info-tip"
import { useCurrentMachine, useMachineLoading } from "@/components/machine-shell"
import { Input } from "@/components/input"
import { TextSkeleton } from "@/components/skeletons"
import { useShellState } from "@/lib/use-shell-state"

const schemes = [
  { value: "http", label: "http" },
  { value: "https", label: "https" },
]

/** What the setting is for, beside its label. */
export const FrontDeskTip = () => (
  <InfoTip label="About the front desk">Names that match no service open this port.</InfoTip>
)

/**
 * The Details' "Front desk" value: where a name that matches no service goes on this machine (a reverse proxy such as
 * Traefik or Caddy). It reads like every other value; those who manage the machine edit it in place, in the same row.
 */
export function FrontDesk() {
  const machine = useCurrentMachine()
  const loading = useMachineLoading()
  const workspace = useWorkspace()?.id ?? ""
  const desk = useApiQuery({ ...frontDeskQuery(workspace, machine.id), enabled: Boolean(workspace) && !loading })
  // undefined: not edited yet; false: an edit just closed.
  const [editing, setEditing] = useShellState<boolean>("front-desk.tsx:editing")
  if (desk.isError) return <span className="text-destructive">Couldn’t load the front desk.</span>
  if (!desk.data) return <TextSkeleton line={machine.can_maintain ? "h-8" : "font-mono text-code"} className="w-24" />
  if (editing)
    return <Editor workspace={workspace} machine={machine} current={desk.data} onDone={() => setEditing(false)} />
  return (
    <div className="group/title flex min-w-0 items-center gap-1">
      <span className="font-mono text-code whitespace-nowrap">
        {desk.data.scheme} on {desk.data.port}
      </span>
      {machine.can_maintain && (
        <EditPencil label="Edit front desk" returned={editing === false} onClick={() => setEditing(true)} />
      )}
    </div>
  )
}

function Editor({
  workspace,
  machine,
  current,
  onDone,
}: {
  workspace: string
  machine: Machine
  current: Desk
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const [portText, setPortText] = useShellState("front-desk.tsx:portText", String(current.port))
  const [scheme, setScheme] = useShellState("front-desk.tsx:scheme", current.scheme)
  const port = Number(portText)
  const save = useMutation({
    mutationFn: () => saveFrontDesk(workspace, machine.id, { port, scheme }),
    onSuccess: (saved) => {
      queryClient.setQueryData(frontDeskQuery(workspace, machine.id).queryKey, saved)
      toast.success(`Front desk set to ${saved.scheme} on ${saved.port}`)
      onDone()
    },
    // A toast, as for Keep awake above it: a line under the field would move the grid.
    onError: (error) => errorToastOf(error),
  })
  return (
    <form
      className="flex min-w-0 items-center gap-1 font-mono text-code"
      onSubmit={(event) => {
        event.preventDefault()
        if (port === current.port && scheme === current.scheme) onDone()
        else if (validPort(port) && !save.isPending) save.mutate()
      }}
      // Escape in the scheme's open menu (a portal) closes only the menu.
      onKeyDown={(event) =>
        event.key === "Escape" && event.currentTarget.contains(event.target as Node) && !save.isPending && onDone()
      }
    >
      <Choice
        name="front-desk-scheme"
        label={scheme}
        value={scheme}
        options={schemes}
        onChange={(next) => setScheme(next as Desk["scheme"])}
      />
      <span className="mx-1">on</span>
      <Input
        autoFocus
        aria-label="Front desk port"
        inputMode="numeric"
        value={portText}
        // Only a port can be typed, so there is nothing to explain when it is wrong.
        onChange={(event) =>
          /^\d*$/.test(event.target.value) && Number(event.target.value) <= 65535 && setPortText(event.target.value)
        }
        aria-invalid={!validPort(port)}
        size={5}
        className={`${inPlaceInput} font-mono text-code md:text-code`}
        autoComplete="off"
      />
      <InPlaceButtons pending={save.isPending} invalid={!validPort(port)} onCancel={onDone} />
    </form>
  )
}
