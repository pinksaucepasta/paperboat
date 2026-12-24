"use client"

import { CheckCircleIcon, FileIcon, UploadSimpleIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"
import { useWorkspace, type Machine } from "@/lib/api"
import type { PhoneMachine } from "@/lib/phones"
import { InboxUploadFailed, uploadToInbox } from "@/lib/terminal/inbox-upload"
import { fileKeys, sendInboxFile, sendInboxFileToPhone, type InboxFile, type InboxSendUpdate } from "@/lib/files"
import { formatBytes } from "@/lib/format"
import { formatDuration } from "@/lib/recordings"
import { cn } from "@/lib/utils"
import { Choice } from "@/components/choice"
import { DestinationChips, phoneDestination, useDestinations, type Destination } from "@/components/files/destinations"
import { Button } from "@/components/button"
import { Field, FieldLabel } from "@/components/ui/field"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { useShellState } from "@/lib/use-shell-state"

/** What a row shows of a file: one from this browser, or one already in a machine's Inbox. */
type Item = { name: string; size: number }
type Upload = { file: Item; progress: number; state: "waiting" | "sending" | "sent" | "failed"; error?: string }
type Run = {
  destination: Destination
  /** The machine that holds the files for a phone. */
  holder?: string
  /** Who carries an Inbox file, once it is known. */
  by?: InboxSendUpdate["by"]
  uploads: Upload[]
  /** Bytes sent since `started` (performance.now()). */
  sent?: number
  started?: number
}

/** `choose`: no machine is in context (the Choose machine page), so none is picked until the person picks. */
export function SendFilesButton({
  machine,
  phone,
  choose,
  variant,
}: {
  machine?: Machine
  /** A phone to send to, already chosen. */
  phone?: PhoneMachine
  choose?: boolean
  variant?: "secondary"
}) {
  const [open, setOpen] = useShellState("files/file-dialogs.tsx:open", false)
  return (
    <>
      <Button size="lg" variant={variant} onClick={() => setOpen(true)}>
        <UploadSimpleIcon data-icon="inline-start" />
        Send files
      </Button>
      {open && <SendFilesDialog machine={machine} phone={phone} choose={choose} onClose={() => setOpen(false)} />}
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

const files = (count: number) => `${count} ${count === 1 ? "file" : "files"}`

/** Sent files and failures across the runs, in the status line's words. */
function statusLine(runs: Run[], busy: boolean, from?: string) {
  if (busy && runs.some((run) => run.by === "page")) return `Keep this page open until it is done.${pace(runs)}`
  if (busy && from && runs.some((run) => run.by === "machine"))
    return `${from} is sending it. You can close this.${pace(runs)}`
  if (runs.length > 1) {
    if (busy) return `Sending to ${runs.length} machines…${pace(runs)}`
    const failed = runs.filter((run) => run.uploads.some((entry) => entry.state === "failed")).length
    return failed
      ? `Sent to ${runs.length - failed} of ${runs.length} machines. ${failed} failed.`
      : `Sent ${files(runs[0].uploads.length)} to ${runs.length} machines.`
  }
  const [{ destination, holder, uploads }] = runs
  if (busy)
    return `Sending to ${destination.kind === "phone" && !destination.online ? holder : destination.label}…${pace(runs)}`
  const sent = uploads.filter((entry) => entry.state === "sent").length
  if (!sent) return `Nothing was sent to ${destination.label}.`
  // A closed phone has nothing yet: the line says where the files are and what brings them over.
  if (destination.kind === "phone" && !destination.online)
    return `${holder} has ${files(sent)} for ${destination.label}. Open Paperboat there to get ${sent === 1 ? "it" : "them"}. ${holder} must be on at that time.`
  return `Sent ${sent} of ${uploads.length} to ${destination.label}’s Inbox.`
}

/** " 12 MB of 340 MB, 2.1 MB/s, about 3 min left" once the first second shows a speed. */
function pace(runs: Run[]) {
  const total = runs.reduce((sum, run) => sum + run.uploads.reduce((size, { file }) => size + file.size, 0), 0)
  const sent = runs.reduce((sum, run) => sum + (run.sent ?? 0), 0)
  const seconds = (performance.now() - Math.min(...runs.map((run) => run.started ?? Infinity))) / 1000
  if (!sent) return ` ${formatBytes(total)}`
  const speed = sent / seconds
  return ` ${formatBytes(sent)} of ${formatBytes(total)}${seconds > 1 && sent < total ? `, ${formatBytes(speed)}/s, about ${formatDuration(Math.ceil((total - sent) / speed))} left` : ""}`
}

/** Bytes sent so far, shared out over the files in order for the per-file bars. */
function fileStates(files: Item[], transferredBytes: number, filesDone: number): Partial<Upload>[] {
  let before = 0
  return files.map((file, index) => {
    const progress = file.size ? Math.min(1, Math.max(0, (transferredBytes - before) / file.size)) : 0
    before += file.size
    return index < filesDone ? { state: "sent", progress: 1 } : { state: "sending", progress }
  })
}

/** The drop target: drop files on it or click to choose them. */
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
 * Sends files to one or more machines' Inboxes. The destinations are one line above the drop zone ("To homelab ✕
 * Pixel 6a ✕ Add machine ▾"), so dropping is the only step; each file shows its own progress. A machine takes the
 * files over its encrypted terminal connection. A phone never listens: a machine holds its files ("Machine that keeps the files")
 * until Paperboat is open on it.
 *
 * With `inbox` the file is already in a machine's Inbox ("Send to…" on its row): that machine sends it to another machine
 * itself, or holds its own copy for a phone, and the page may close meanwhile. Only a machine that isn't signed in as this
 * person can't: then the page carries the file to the other machine.
 */
export function SendFilesDialog({
  machine,
  phone,
  inbox,
  choose,
  files: initialFiles,
  onClose,
}: {
  machine?: Machine
  phone?: PhoneMachine
  inbox?: { machine: Pick<Machine, "id" | "alias">; file: InboxFile }
  choose?: boolean
  files?: File[]
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const { all, holders, pending } = useDestinations()
  const [holderId, setHolderId] = useShellState("files/file-dialogs.tsx:holder", "")
  const holder =
    [holderId, machine?.id].map((id) => holders.find((entry) => entry.id === id)).find(Boolean) ?? holders[0]
  const canHold = Boolean(inbox || holder)
  const options = all.filter((entry) => entry.id !== inbox?.machine.id)
  // A phone opened from its own row or page is a destination before the list of phones has loaded.
  if (phone && !options.some((entry) => entry.id === phone.id)) options.push(phoneDestination(phone))
  const usable = options.filter((entry) => (entry.kind === "phone" ? canHold : holders.some((h) => h.id === entry.id)))
  // Until the person changes it, the destination is the row's or page's own machine. Only with none in context is it the
  // first machine that can take files: another machine than the one shown is never picked silently.
  const [picked, setPicked] = useShellState<string[]>("files/file-dialogs.tsx:picked")
  const context = phone?.id ?? machine?.id
  const fallback =
    choose || inbox ? undefined : usable.find((entry) => (context ? entry.id === context : entry.kind === "machine"))
  const selected = picked ? usable.filter((entry) => picked.includes(entry.id)) : fallback ? [fallback] : []
  const ids = selected.map((entry) => entry.id)
  const phones = selected.filter((entry) => entry.kind === "phone")
  const [runs, setRuns] = useState<Run[]>([])
  const cancels = useRef<(() => void)[]>([])

  const update = (run: number, changes: Partial<Upload>[]) =>
    setRuns((current) =>
      current.map((entry, at) =>
        at === run
          ? { ...entry, uploads: entry.uploads.map((upload, index) => ({ ...upload, ...changes[index] })) }
          : entry,
      ),
    )

  /** One destination's send; it never rejects, so one failing destination never stops the others. */
  const sendTo = async (run: number, target: Destination, chosen: File[], count: number) => {
    const each = (change: Partial<Upload>) => Array.from({ length: count }, () => change)
    update(run, each({ state: "sending" }))
    try {
      if (inbox && target.kind === "phone") {
        await sendInboxFileToPhone(inbox.machine.id, inbox.file.id, target.id, workspace?.id ?? "personal")
      } else if (inbox) {
        const send = sendInboxFile(
          inbox.machine,
          workspace?.id ?? "personal",
          inbox.file,
          target,
          ({ by, fraction }) => {
            update(run, [{ progress: fraction }])
            setRuns((current) =>
              current.map((entry, at) => (at === run ? { ...entry, by, sent: fraction * inbox.file.size } : entry)),
            )
          },
        )
        cancels.current.push(send.cancel)
        await send.done
      } else {
        // One connection per machine; it takes the files in batches, one after another, shown as one list.
        const upload = uploadToInbox(
          target.kind === "phone" ? holder! : target.machine,
          workspace?.id ?? "personal",
          chosen,
          ({ transferredBytes, filesDone }) => {
            update(run, fileStates(chosen, transferredBytes, filesDone))
            setRuns((current) =>
              current.map((entry, at) => (at === run ? { ...entry, sent: transferredBytes } : entry)),
            )
          },
          target.kind === "phone" ? target : undefined,
        )
        cancels.current.push(upload.cancel)
        await upload.done
      }
      update(run, each({ state: "sent", progress: 1 }))
    } catch (error) {
      // Files of the batches before the failed one arrived; the rest keep the reason.
      const delivered = error instanceof InboxUploadFailed ? error.filesDone : 0
      update(
        run,
        Array.from({ length: count }, (_, index) =>
          index < delivered ? { state: "sent", progress: 1 } : { state: "failed", error: (error as Error).message },
        ),
      )
    }
  }

  const start = async (items: Item[], chosen: File[]) => {
    if (!selected.length || !items.length) return
    const targets = selected
    setRuns(
      targets.map((destination) => ({
        destination,
        holder: inbox?.machine.alias ?? holder?.alias,
        started: performance.now(),
        uploads: items.map((file) => ({ file, progress: 0, state: "waiting" })),
      })),
    )
    await Promise.all(targets.map((entry, run) => sendTo(run, entry, chosen, items.length)))
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: fileKeys.inboxes }),
      // A phone's row and page say what waits for it.
      phones.length > 0 && queryClient.invalidateQueries({ queryKey: ["machines"] }),
    ])
  }
  const startFiles = (chosen: File[]) => start(chosen, chosen)
  const startInbox = () => void (inbox && start([inbox.file], []))

  // Files dropped on the page start as soon as there's a machine to take them.
  const started = useRef(false)
  useEffect(() => {
    if (!initialFiles?.length || started.current || !selected.length) return
    started.current = true
    void startFiles(initialFiles)
  })

  const busy = runs.some((run) => run.uploads.some((entry) => entry.state === "waiting" || entry.state === "sending"))
  const several = runs.length > 1
  // Dropped files wait in the drop zone until a machine is chosen (then the effect above sends them).
  const waiting = initialFiles?.length ?? 0
  const close = () => {
    cancels.current.forEach((cancel) => cancel())
    onClose()
  }

  return (
    <Dialog open onOpenChange={(next) => !next && close()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle className={cn(inbox && "truncate pr-8")}>
            {inbox ? `Send ${inbox.file.name}` : "Send files"}
          </DialogTitle>
        </DialogHeader>
        {runs.length ? (
          <div className="flex min-w-0 flex-col gap-3">
            <div className="flex max-h-72 flex-col gap-3 overflow-y-auto">
              {runs.map((run) => (
                <section key={run.destination.id} className="flex min-w-0 flex-col gap-2">
                  {several && (
                    <h3 className="flex items-baseline justify-between gap-3 text-xs">
                      <span className="min-w-0 truncate font-medium">{run.destination.label}</span>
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
              {statusLine(runs, busy, inbox?.machine.alias)}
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
            <DestinationChips
              selected={selected}
              rest={options.filter((entry) => !ids.includes(entry.id))}
              pending={pending}
              canHold={canHold}
              onAdd={(id) => setPicked([...ids, id])}
              onRemove={(id) => setPicked(ids.filter((entry) => entry !== id))}
            />
            {!inbox && (
              <FileDropZone
                disabled={!selected.length}
                title={waiting ? `${files(waiting)} waiting` : undefined}
                hint={waiting ? "They send once you choose a machine" : undefined}
                onFiles={(chosen) => void startFiles(chosen)}
              />
            )}
            {phones.length > 0 && !inbox && holder && (
              <Field className="gap-1.5">
                <FieldLabel>Machine that keeps the files until then</FieldLabel>
                <Choice
                  field
                  min={1}
                  name="files-phone-holder"
                  title="Machine that keeps the files"
                  value={holder.id}
                  options={holders.map((entry) => ({ value: entry.id, label: entry.alias }))}
                  onChange={setHolderId}
                />
              </Field>
            )}
            <SendNote
              selected={selected}
              usable={usable.length > 0}
              pending={pending}
              holder={inbox?.machine.alias ?? holder?.alias}
            />
            {inbox && (
              <DialogFooter>
                <Button variant="secondary" size="lg" onClick={onClose}>
                  Cancel
                </Button>
                <Button size="lg" onClick={startInbox} disabled={!selected.length}>
                  Send
                </Button>
              </DialogFooter>
            )}
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

/** What will happen to the files: where they land, or what a closed phone needs to receive them. */
function SendNote({
  selected,
  usable,
  pending,
  holder,
}: {
  selected: Destination[]
  usable: boolean
  pending: boolean
  holder?: string
}) {
  const closed = selected.filter((entry) => entry.kind === "phone" && !entry.online)
  const text = !selected.length
    ? pending || usable
      ? undefined
      : "No machine can receive files right now. Bring a computer online to send."
    : closed.length
      ? `${closed.length === 1 ? `${closed[0].label} is` : "Some phones are"} offline. ${holder} keeps the files for up to 7 days and hands them over when you open Paperboat there. ${holder} must be on at that time.`
      : selected.length === 1 && selected[0].kind === "machine"
        ? `Files land in ${selected[0].machine.platform === "darwin" ? "~/Paperboat/Inbox" : "Downloads/Paperboat"} on ${selected[0].label}, unless another folder was chosen there.`
        : undefined
  return text && <p className="text-xs text-muted-foreground">{text}</p>
}
