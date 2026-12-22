"use client"

import { CheckCircleIcon, FileIcon, UploadSimpleIcon, WarningCircleIcon, XIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"
import { toast } from "sonner"
import { useMachines, useWorkspace, type App, type Machine } from "@/lib/api"
import { InboxUploadFailed, uploadToInbox } from "@/lib/terminal/inbox-upload"
import { fileKeys, sendToMachine, type InboxFile } from "@/lib/files"
import { formatBytes } from "@/lib/format"
import { cn } from "@/lib/utils"
import { canHostTerminal } from "@/components/terminal/new-terminal"
import { Choice } from "@/components/choice"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/** A machine can take files while it's online and its Paperboat service receives them. */
export function canReceive(machine: Machine) {
  const receive = machine.capabilities?.file_receive
  return machine.online && Boolean(receive?.configured && receive.observed)
}

type Upload = { file: File; progress: number; state: "waiting" | "sending" | "sent" | "failed"; error?: string }
type Run = { machine: Pick<Machine, "id" | "alias">; uploads: Upload[] }

/** `choose`: no machine is in context (the Choose machine page), so none is picked until the person picks. */
export function SendFilesButton({ machine, choose }: { machine?: Machine; choose?: boolean }) {
  const [open, setOpen] = useShellState("files/file-dialogs.tsx:open", false)
  return (
    <>
      <Button size="lg" onClick={() => setOpen(true)}>
        <UploadSimpleIcon data-icon="inline-start" />
        Send files
      </Button>
      {open && <SendFilesDialog machine={machine} choose={choose} onClose={() => setOpen(false)} />}
    </>
  )
}

function UploadRow({ entry }: { entry: Upload }) {
  return (
    <li className="flex min-w-0 flex-col gap-1.5 rounded-lg bg-surface p-3 text-sm">
      <div className="flex min-w-0 items-center gap-3">
        <FileIcon className="size-4 shrink-0 text-muted-foreground" />
        <span className="min-w-0 flex-1 truncate">{entry.file.name}</span>
        <span className="shrink-0 text-xs text-muted-foreground tabular-nums">
          {entry.state === "sent" ? (
            <CheckCircleIcon weight="fill" className="size-4 text-success" aria-label="Sent" />
          ) : entry.state === "failed" ? (
            <WarningCircleIcon weight="fill" className="size-4 text-destructive" aria-label="Failed" />
          ) : (
            formatBytes(entry.file.size)
          )}
        </span>
      </div>
      {entry.state === "sending" && (
        <div className="h-1 overflow-hidden rounded-full bg-muted">
          <div
            className="h-full bg-primary transition-[width]"
            style={{ width: `${Math.round(entry.progress * 100)}%` }}
          />
        </div>
      )}
      {entry.error && <p className="text-xs text-destructive">{entry.error}</p>}
    </li>
  )
}

/** The chosen machines as removable chips (the last one stays), then the machines still to add. */
function MachineChips({
  selected,
  rest,
  pending,
  onAdd,
  onRemove,
}: {
  selected: Machine[]
  rest: Machine[]
  pending: boolean
  onAdd: (id: string) => void
  onRemove: (id: string) => void
}) {
  return (
    <div className="flex flex-wrap items-center gap-1.5 text-sm text-muted-foreground">
      <span>To</span>
      {selected.map((entry) => (
        <Badge key={entry.id} variant="outline" className="h-6 text-xs font-normal text-foreground">
          {entry.alias}
          {selected.length > 1 && (
            <button
              type="button"
              aria-label={`Remove ${entry.alias}`}
              onClick={() => onRemove(entry.id)}
              className="-mr-1 rounded-full text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
            >
              <XIcon />
            </button>
          )}
        </Badge>
      ))}
      {!selected.length && !rest.length && (
        <span className="font-medium text-foreground">{pending ? "…" : "no machine"}</span>
      )}
      {rest.length > 0 && (
        <Choice
          name="files-add-machine"
          label="Add machine"
          value=""
          min={1}
          options={rest.map((entry) => ({ value: entry.id, label: entry.alias }))}
          onChange={onAdd}
        />
      )}
    </div>
  )
}

/** Sent files and failures across the runs, in the status line's words. */
function statusLine(runs: Run[], busy: boolean) {
  if (runs.length === 1) {
    const { alias } = runs[0].machine
    const sent = runs[0].uploads.filter((entry) => entry.state === "sent").length
    return busy ? `Sending to ${alias}…` : `Sent ${sent} of ${runs[0].uploads.length} to ${alias}’s Inbox.`
  }
  if (busy) return `Sending to ${runs.length} machines…`
  const failed = runs.filter((run) => run.uploads.some((entry) => entry.state === "failed")).length
  return failed
    ? `Sent to ${runs.length - failed} of ${runs.length} machines. ${failed} failed.`
    : `Sent ${runs[0].uploads.length} ${runs[0].uploads.length === 1 ? "file" : "files"} to ${runs.length} machines’ Inboxes.`
}

/** Bytes sent so far, shared out over the files in order for the per-file bars. */
function fileStates(files: File[], transferredBytes: number, filesDone: number): Partial<Upload>[] {
  let before = 0
  return files.map((file, index) => {
    const progress = file.size ? Math.min(1, Math.max(0, (transferredBytes - before) / file.size)) : 0
    before += file.size
    return index < filesDone ? { state: "sent", progress: 1 } : { state: "sending", progress }
  })
}

/** The drop target both send dialogs share: drop files on it or click to choose them. */
function FileDropZone({
  disabled,
  title,
  hint,
  onFiles,
}: {
  disabled: boolean
  /** Replaces "Drop files here" (files already waiting for a destination). */
  title?: string
  hint?: string
  onFiles: (files: File[]) => void
}) {
  const inputRef = useRef<HTMLInputElement>(null)
  const [over, setOver] = useState(false)
  return (
    <>
      <button
        type="button"
        data-file-drop
        disabled={disabled}
        onClick={() => inputRef.current?.click()}
        onDragOver={(event) => {
          event.preventDefault()
          event.dataTransfer.dropEffect = "copy"
          setOver(true)
        }}
        onDragLeave={() => setOver(false)}
        onDrop={(event) => {
          event.preventDefault()
          setOver(false)
          onFiles(Array.from(event.dataTransfer.files))
        }}
        className={cn(
          "flex h-44 flex-col items-center justify-center gap-2 rounded-lg border border-dashed border-input bg-surface text-sm transition-colors outline-none hover:border-ring/60 focus-visible:ring-2 focus-visible:ring-ring/30 disabled:pointer-events-none disabled:opacity-50",
          over && "border-ring bg-ring/5",
        )}
      >
        <UploadSimpleIcon className="size-5 text-muted-foreground" />
        <span className="font-medium">{title ?? (over ? "Drop to send" : "Drop files here")}</span>
        <span className="text-xs text-muted-foreground">{hint ?? "or click to choose"}</span>
      </button>
      <input
        ref={inputRef}
        type="file"
        multiple
        hidden
        onChange={(event) => {
          const chosen = Array.from(event.currentTarget.files ?? [])
          event.currentTarget.value = ""
          onFiles(chosen)
        }}
      />
    </>
  )
}

/**
 * Drop files, they go to one or more machines' Inboxes. The destinations are one line above the
 * drop zone ("To homelab ✕ build ✕ Add machine ▾"), so dropping is the only step; each file shows
 * its own progress.
 */
export function SendFilesDialog({
  machine,
  choose,
  files: initialFiles,
  onClose,
}: {
  machine?: Machine
  choose?: boolean
  files?: File[]
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const machines = useMachines(true)
  const workspace = useWorkspace()
  // The upload rides a terminal connection, so a machine must host terminals as well as receive files.
  const usable = (machines.data ?? []).filter((entry) => canReceive(entry) && canHostTerminal(entry))
  // Until the person changes it, the destination is the page's machine, else the first usable one.
  const [picked, setPicked] = useShellState<string[]>("files/file-dialogs.tsx:picked")
  const fallback = choose ? undefined : (usable.find((entry) => entry.id === machine?.id) ?? usable[0])
  const selected = picked ? usable.filter((entry) => picked.includes(entry.id)) : fallback ? [fallback] : []
  const ids = selected.map((entry) => entry.id)
  const [runs, setRuns] = useState<Run[]>([])
  const cancels = useRef<(() => void)[]>([])

  const update = (run: number, index: number, change: Partial<Upload>) =>
    setRuns((current) =>
      current.map((entry, at) =>
        at === run
          ? { ...entry, uploads: entry.uploads.map((upload, i) => (i === index ? { ...upload, ...change } : upload)) }
          : entry,
      ),
    )

  const sendTo = async (run: number, target: Machine, files: File[]) => {
    // One connection per machine; it takes the files in batches, one after another, shown as one list.
    // Bytes sent so far are shared out over the files in order for the per-file bars.
    const upload = uploadToInbox(target, workspace?.id ?? "personal", files, ({ transferredBytes, filesDone }) =>
      fileStates(files, transferredBytes, filesDone).forEach((change, index) => update(run, index, change)),
    )
    cancels.current.push(upload.cancel)
    files.forEach((_, index) => update(run, index, { state: "sending" }))
    try {
      await upload.done
      files.forEach((_, index) => update(run, index, { state: "sent", progress: 1 }))
    } catch (error) {
      // Files of the batches before the failed one arrived; the rest keep the machine's reason.
      const delivered = error instanceof InboxUploadFailed ? error.filesDone : 0
      files.forEach((_, index) =>
        update(
          run,
          index,
          index < delivered ? { state: "sent", progress: 1 } : { state: "failed", error: (error as Error).message },
        ),
      )
    }
  }

  const start = async (files: File[]) => {
    if (!selected.length || !files.length) return
    const targets = selected
    setRuns(
      targets.map((entry) => ({
        machine: entry,
        uploads: files.map((file) => ({ file, progress: 0, state: "waiting" })),
      })),
    )
    // Machines run in parallel; one failing never stops the others (sendTo catches its own errors).
    await Promise.all(targets.map((entry, run) => sendTo(run, entry, files)))
    await queryClient.invalidateQueries({ queryKey: fileKeys.inboxes })
  }

  // Files dropped on the page start as soon as there's a machine to take them.
  const started = useRef(false)
  useEffect(() => {
    if (!initialFiles?.length || started.current || !selected.length) return
    started.current = true
    void start(initialFiles)
  })

  const busy = runs.some((run) => run.uploads.some((entry) => entry.state === "waiting" || entry.state === "sending"))
  const several = runs.length > 1
  // Dropped files wait in the drop zone until a machine is chosen (then the effect above sends them).
  const waiting = initialFiles?.length ?? 0
  const plural = selected.length > 1

  return (
    <Dialog
      open
      onOpenChange={(next) => {
        if (next) return
        cancels.current.forEach((cancel) => cancel())
        onClose()
      }}
    >
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Send files</DialogTitle>
        </DialogHeader>
        {runs.length ? (
          <div className="flex min-w-0 flex-col gap-3">
            <div className="flex max-h-72 flex-col gap-3 overflow-y-auto">
              {runs.map((run) => (
                <section key={run.machine.id} className="flex min-w-0 flex-col gap-2">
                  {several && (
                    <h3 className="flex items-baseline justify-between gap-3 text-xs">
                      <span className="min-w-0 truncate font-medium">{run.machine.alias}</span>
                      <span className="shrink-0 text-muted-foreground tabular-nums">
                        {run.uploads.filter((entry) => entry.state === "sent").length} of {run.uploads.length} sent
                      </span>
                    </h3>
                  )}
                  <ul className="flex flex-col gap-2">
                    {run.uploads.map((entry, index) => (
                      <UploadRow key={index} entry={entry} />
                    ))}
                  </ul>
                </section>
              ))}
            </div>
            <p className="text-xs text-muted-foreground" role="status">
              {statusLine(runs, busy)}
            </p>
            {!busy && (
              <DialogFooter>
                <Button size="lg" onClick={onClose}>
                  Done
                </Button>
              </DialogFooter>
            )}
          </div>
        ) : (
          <>
            <MachineChips
              selected={selected}
              rest={usable.filter((entry) => !ids.includes(entry.id))}
              pending={machines.isPending}
              onAdd={(id) => setPicked([...ids, id])}
              onRemove={(id) => setPicked(ids.filter((entry) => entry !== id))}
            />
            <FileDropZone
              disabled={!selected.length}
              title={waiting ? `${waiting} ${waiting === 1 ? "file" : "files"} waiting` : undefined}
              hint={waiting ? "They send once you choose a machine" : undefined}
              onFiles={(chosenFiles) => void start(chosenFiles)}
            />
            <p className="text-xs text-muted-foreground">
              {selected.length
                ? `Files land in ${plural ? "each machine’s" : `${selected[0].alias}’s`} Paperboat Inbox, in its Downloads folder.`
                : machines.isPending
                  ? "Files land in the machine’s Paperboat Inbox, in its Downloads folder."
                  : usable.length
                    ? "Choose a machine to send to"
                    : "No machine can receive files right now. Bring a machine online to send."}
            </p>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

/**
 * "Send files…" on a phone or TV in the Devices list. An app never listens, so a machine that receives files holds
 * them until the app collects them while Paperboat is open on it; the upload rides that machine's encrypted terminal
 * connection like a send to a machine.
 */
export function SendToAppDialog({ app, onClose }: { app: App; onClose: () => void }) {
  const machines = useMachines(true)
  const workspace = useWorkspace()
  const holders = (machines.data ?? []).filter((entry) => canReceive(entry) && canHostTerminal(entry))
  const [picked, setPicked] = useState("")
  const holder = holders.find((entry) => entry.id === picked) ?? holders[0]
  const [uploads, setUploads] = useState<Upload[]>([])
  const cancel = useRef<() => void>(undefined)
  const busy = uploads.some((entry) => entry.state === "sending")

  const start = async (files: File[]) => {
    if (!holder || !files.length || uploads.length) return
    setUploads(files.map((file) => ({ file, progress: 0, state: "sending" })))
    const change = (states: Partial<Upload>[]) =>
      setUploads((current) => current.map((upload, index) => ({ ...upload, ...states[index] })))
    const upload = uploadToInbox(
      holder,
      workspace?.id ?? "personal",
      files,
      ({ transferredBytes, filesDone }) => change(fileStates(files, transferredBytes, filesDone)),
      app,
    )
    cancel.current = upload.cancel
    try {
      await upload.done
      change(files.map(() => ({ state: "sent", progress: 1 })))
    } catch (error) {
      // The files of the batches before the failed one are held already; the rest keep the reason.
      const delivered = error instanceof InboxUploadFailed ? error.filesDone : 0
      change(files.map((_, index) => (index < delivered ? { state: "sent", progress: 1 } : { state: "failed", error: (error as Error).message })))
    }
  }

  const sent = uploads.filter((entry) => entry.state === "sent").length
  return (
    <Dialog
      open
      onOpenChange={(next) => {
        if (next) return
        cancel.current?.()
        onClose()
      }}
    >
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Send files to {app.label}</DialogTitle>
        </DialogHeader>
        {uploads.length ? (
          <div className="flex min-w-0 flex-col gap-3">
            <ul className="flex max-h-72 flex-col gap-2 overflow-y-auto">
              {uploads.map((entry, index) => (
                <UploadRow key={index} entry={entry} />
              ))}
            </ul>
            <p className="text-xs text-muted-foreground" role="status">
              {busy
                ? `Sending to ${app.label}…`
                : `Sent ${sent} of ${uploads.length}. ${app.label} receives them when Paperboat is open on it.`}
            </p>
            {!busy && (
              <DialogFooter>
                <Button size="lg" onClick={onClose}>
                  Done
                </Button>
              </DialogFooter>
            )}
          </div>
        ) : (
          <>
            {holder && (
              <div className="flex flex-wrap items-center gap-1.5 text-sm text-muted-foreground">
                <span>Held on</span>
                <Choice
                  name="files-app-holder"
                  label={holder.alias}
                  value={holder.id}
                  min={2}
                  options={holders.map((entry) => ({ value: entry.id, label: entry.alias }))}
                  onChange={setPicked}
                />
              </div>
            )}
            <FileDropZone disabled={!holder} onFiles={(files) => void start(files)} />
            <p className="text-xs text-muted-foreground">
              {holder
                ? `${app.label} receives them in its Paperboat Inbox when Paperboat is open on it.`
                : machines.isPending
                  ? "Files wait on a machine until the app collects them."
                  : `No machine can hold files for ${app.label} right now. Bring a machine online to send.`}
            </p>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

/** "Send to…" on an Inbox file: copies it to another machine's Inbox, machine to machine. */
export function SendToMachineDialog({
  machine,
  file,
  onClose,
}: {
  machine: Pick<Machine, "id" | "alias">
  file: InboxFile
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const machines = useMachines(true)
  const others = (machines.data ?? []).filter((entry) => entry.id !== machine.id && canReceive(entry))
  const [chosen, setChosen] = useShellState<string>("files/file-dialogs.tsx:chosen")
  const target = others.find((entry) => entry.id === chosen) ?? others[0]
  const send = useMutation({
    mutationFn: () => sendToMachine(machine.id, file.id, target!.id),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: fileKeys.inboxes })
      toast.success(`${file.name} sent to ${target!.alias}`)
      onClose()
    },
  })
  return (
    <Dialog open onOpenChange={(next) => !next && !send.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Send {file.name}</DialogTitle>
        </DialogHeader>
        <div className="flex flex-wrap items-center gap-x-1.5 text-sm text-muted-foreground">
          <span>From {machine.alias} to</span>
          <Choice
            name="files-target-machine"
            label={target?.alias ?? (machines.isPending ? "…" : "no machine")}
            value={target?.id ?? ""}
            options={others.map((entry) => ({ value: entry.id, label: entry.alias }))}
            onChange={setChosen}
          />
        </div>
        <p className="text-xs text-muted-foreground">
          {target
            ? `Sends directly from ${machine.alias} to ${target.alias} (${formatBytes(file.size)}).`
            : "None of your other machines can take files right now."}
        </p>
        {send.isError && (
          <p className="text-sm text-destructive">
            <ErrorMessage error={send.error} />
          </p>
        )}
        <DialogFooter>
          <Button variant="secondary" size="lg" onClick={onClose} disabled={send.isPending}>
            Cancel
          </Button>
          <Button size="lg" onClick={() => send.mutate()} disabled={!target || send.isPending}>
            {send.isPending ? "Sending…" : "Send"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
