"use client"

import { CheckCircleIcon, FileIcon, FolderIcon, UploadSimpleIcon, WarningCircleIcon } from "@phosphor-icons/react"
import { useQueries, useQueryClient } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"
import { useWorkspace, type Machine } from "@/lib/api"
import type { PhoneMachine } from "@/lib/phones"
import { InboxUploadFailed, uploadToInbox } from "@/lib/terminal/inbox-upload"
import {
  fileKeys,
  holdersQuery,
  inboxNames,
  inboxSize,
  sendForLater,
  sendInboxFile,
  sendInboxFileToPhone,
  type InboxFile,
  type InboxSendUpdate,
} from "@/lib/files"
import { sendToEach } from "@/lib/send-many"
import { droppedFiles, isFolder } from "@/lib/folder-upload"
import { formatBytes } from "@/lib/format"
import { formatDuration } from "@/lib/recordings"
import { cn } from "@/lib/utils"
import { Choice } from "@/components/choice"
import {
  DestinationChips,
  isOfflineComputer,
  phoneDestination,
  useDestinations,
  type Destination,
} from "@/components/files/destinations"
import { Button } from "@/components/button"
import { ChooseFolder } from "@/components/files/choose-folder"
import { errorToast } from "@/components/error-reference"
import { Field, FieldLabel } from "@/components/ui/field"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { useShellState } from "@/lib/use-shell-state"

/** What a row shows of a file: one from this browser, or one already in a machine's Inbox. */
type Item = Pick<InboxFile, "name" | "size" | "folder" | "items">
type Upload = { file: Item; progress: number; state: "waiting" | "sending" | "sent" | "failed"; error?: string }
type Run = {
  destination: Destination
  /** The machine that holds the files for a phone or an offline computer; "" when storage does. */
  holder?: string
  /** Who carries an Inbox file, once it is known. */
  by?: InboxSendUpdate["by"]
  uploads: Upload[]
  /** Bytes sent since `started` (performance.now()). */
  sent?: number
  started?: number
}

/** The sends to offline computers, by the machine that sends them. */
type LaterSends = Map<string, ReturnType<typeof sendForLater>>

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
  const Icon = entry.file.folder || isFolder(entry.file) ? FolderIcon : FileIcon
  return (
    <li className="flex min-w-0 flex-col gap-1.5 rounded-lg bg-surface p-3 text-sm">
      <div className="flex min-w-0 items-center gap-3">
        <Icon className="size-4 shrink-0 text-muted-foreground" />
        <span className="min-w-0 flex-1 truncate">{entry.file.name}</span>
        <span className="shrink-0 text-xs text-muted-foreground tabular-nums">
          {entry.state === "sent" ? (
            <CheckCircleIcon weight="fill" className="size-4 text-success" aria-label="Sent" />
          ) : entry.state === "failed" ? (
            <WarningCircleIcon weight="fill" className="size-4 text-destructive" aria-label="Failed" />
          ) : (
            inboxSize(entry.file)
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
    return `${from} is sending ${runs[0].uploads.length === 1 ? "it" : "them"}. You can close this.${pace(runs)}`
  if (runs.length > 1) {
    if (busy) return `Sending to ${runs.length} machines…${pace(runs)}`
    const failed = runs.filter((run) => run.uploads.some((entry) => entry.state === "failed")).length
    return failed
      ? `Sent to ${runs.length - failed} of ${runs.length} machines. ${failed} failed.`
      : `Sent ${files(runs[0].uploads.length)} to ${runs.length} machines.`
  }
  const [{ destination, holder, uploads }] = runs
  if (busy) {
    const place = destination.online ? destination.label : holder || `storage for ${destination.label}`
    return `Sending to ${place}…${isOfflineComputer(destination) ? " Keep this page open until it is done." : ""}${pace(runs)}`
  }
  const sent = uploads.filter((entry) => entry.state === "sent").length
  if (!sent) return `Nothing was sent to ${destination.label}.`
  // A closed phone has nothing yet: the line says where the files are and what brings them over.
  if (destination.kind === "phone" && !destination.online)
    return `${holder} has ${files(sent)} for ${destination.label}. Open Paperboat there to get ${sent === 1 ? "it" : "them"}. ${holder} must be on at that time.`
  if (isOfflineComputer(destination))
    return holder
      ? `${holder} has ${files(sent)} for ${destination.label} and sends ${sent === 1 ? "it" : "them"} when ${destination.label} is back. ${holder} must be on at that time.`
      : `${files(sent)} in storage for ${destination.label}. ${sent === 1 ? "It arrives" : "They arrive"} when it is back.`
  return `Sent ${sent} of ${uploads.length} to ${destination.label}’s Inbox.`
}

/** " 12 MB of 340 MB, 2.1 MB/s, about 3 min left" once the first second shows a speed. */
function pace(runs: Run[]) {
  const total = runs.reduce((sum, run) => sum + run.uploads.reduce((size, { file }) => size + file.size, 0), 0)
  const sent = runs.reduce((sum, run) => sum + (run.sent ?? 0), 0)
  const seconds = (performance.now() - Math.min(...runs.map((run) => run.started ?? Infinity))) / 1000
  if (!total) return "" // a folder: its size is not known here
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
  /** Replaces "Drop files or folders here" (files already waiting for a destination). */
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
          droppedFiles(event.dataTransfer).then(onFiles, (error: Error) =>
            errorToast("Couldn’t take the folder", error),
          )
        }}
        className={cn(
          "flex h-44 flex-col items-center justify-center gap-2 rounded-lg border border-dashed border-input bg-surface text-sm transition-colors outline-none hover:border-ring/60 focus-visible:ring-2 focus-visible:ring-ring/30 disabled:pointer-events-none disabled:opacity-50",
          over && "border-ring bg-ring/5",
        )}
      >
        <UploadSimpleIcon className="size-5 text-muted-foreground" />
        <span className="font-medium">{title ?? (over ? "Drop to send" : "Drop files or folders here")}</span>
        <span className="text-xs text-muted-foreground">{hint ?? "or click to choose files"}</span>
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
 * until Paperboat is open on it. Files for a computer that is offline wait in storage, or on such a machine without it;
 * one of the person's own machines sends them there (sendForLater).
 *
 * With `inbox` the files are already in a machine's Inbox ("Send to…"): that machine sends them to another machine
 * itself, or holds its own copies for a phone, and the page may close meanwhile. Only a machine that isn't signed in as this
 * person can't: then the page carries the files to the other machine.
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
  inbox?: { machine: Pick<Machine, "id" | "alias">; files: InboxFile[] }
  choose?: boolean
  files?: File[]
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const { all, holders, carriers, pending } = useDestinations()
  const [holderId, setHolderId] = useShellState("files/file-dialogs.tsx:holder", "")
  const canHold = Boolean(inbox || holders.length)
  // The machine that sends to an offline computer.
  const carrier = inbox?.machine ?? carriers.find((entry) => entry.id === machine?.id) ?? carriers[0]
  // The app collects files, not folders.
  const options = all.filter(
    (entry) => entry.id !== inbox?.machine.id && !(entry.kind === "phone" && inbox?.files.some((file) => file.folder)),
  )
  // A phone opened from its own row or page is a destination before the list of phones has loaded.
  if (phone && !options.some((entry) => entry.id === phone.id)) options.push(phoneDestination(phone))
  const usable = options.filter((entry) =>
    entry.kind === "phone"
      ? canHold
      : entry.online
        ? holders.some((h) => h.id === entry.id)
        : Boolean(carrier && entry.machine.capabilities?.file_receive?.configured),
  )
  // Until the person changes it, the destination is the row's or page's own machine. Only with none in context is it the
  // first machine that can take files: another machine than the one shown is never picked silently.
  const [picked, setPicked] = useShellState<string[]>("files/file-dialogs.tsx:picked")
  const context = phone?.id ?? machine?.id
  const fallback =
    choose || inbox
      ? undefined
      : usable.find((entry) => (context ? entry.id === context : entry.kind === "machine" && entry.online))
  const selected = picked ? usable.filter((entry) => picked.includes(entry.id)) : fallback ? [fallback] : []
  const ids = selected.map((entry) => entry.id)
  const phones = selected.filter((entry) => entry.kind === "phone")
  const later = selected.filter(isOfflineComputer)
  const keepers = useQueries({
    queries: carrier ? later.map((entry) => holdersQuery(carrier.id, entry.id, workspace?.id ?? "personal")) : [],
  })
  const known = keepers.every((query) => query.data)
  const unkept = keepers.flatMap((query) => (query.data && !query.data.stored ? [query.data] : []))
  // One machine keeps the files of every destination that needs one, so only those that can for all of them are offered.
  const keeperOptions = [
    ...(phones.length && !inbox ? holders.map((entry) => ({ id: entry.id, alias: entry.alias })) : []),
    ...unkept.flatMap((list) => list.holders.map((entry) => ({ id: entry.machine_id, alias: entry.name }))),
  ].filter(
    (entry, index, every) =>
      every.findIndex((other) => other.id === entry.id) === index &&
      (!phones.length || inbox || holders.some((other) => other.id === entry.id)) &&
      unkept.every((list) => list.holders.some((other) => other.machine_id === entry.id)),
  )
  const holder =
    [holderId, machine?.id, carrier?.id]
      .map((id) => keeperOptions.find((entry) => entry.id === id))
      .find((entry) => entry) ?? keeperOptions[0]
  const needsHolder = unkept.length > 0 || (phones.length > 0 && !inbox)
  const ready = selected.length > 0 && known && (!needsHolder || Boolean(holder))
  const storedFor = (entry: Destination) => Boolean(keepers[later.indexOf(entry)]?.data?.stored)
  const [runs, setRuns] = useState<Run[]>([])
  const cancels = useRef<(() => void)[]>([])
  /** Closing the page also drops the sends that have not started. */
  const closed = useRef(false)

  const update = (run: number, changes: Partial<Upload>[]) =>
    setRuns((current) =>
      current.map((entry, at) =>
        at === run
          ? { ...entry, uploads: entry.uploads.map((upload, index) => ({ ...upload, ...changes[index] })) }
          : entry,
      ),
    )

  // The machine that keeps the files takes them itself when it is the person's own: they travel once.
  const carrierFor = (target: Destination) =>
    carriers.find((entry) => !storedFor(target) && entry.id === holder?.id) ?? carrier!
  /** The machine this page uploads to for a destination. */
  const takenBy = (target: Destination) =>
    target.kind === "phone" ? holder!.id : isOfflineComputer(target) ? carrierFor(target).id : target.id

  /** One Inbox file's send to one destination. It fails alone, as in its row. */
  const sendOne = async (
    run: number,
    index: number,
    file: InboxFile,
    target: Destination,
    place: Parameters<typeof sendInboxFile>[3],
  ) => {
    const { machine: from } = inbox!
    const id = workspace?.id ?? "personal"
    const one = (change: Partial<Upload>) => {
      const changes: Partial<Upload>[] = []
      changes[index] = change
      update(run, changes)
    }
    try {
      if (target.kind === "phone") await sendInboxFileToPhone(from.id, file.id, target.id, id)
      else {
        const send = sendInboxFile(from, id, file, place, ({ by, fraction }) => {
          one({ progress: fraction })
          setRuns((current) =>
            current.map((entry, at) =>
              at === run
                ? {
                    ...entry,
                    by,
                    sent: entry.uploads.reduce((sum, upload) => sum + upload.progress * upload.file.size, 0),
                  }
                : entry,
            ),
          )
        })
        cancels.current.push(send.cancel)
        await send.done
      }
      one({ state: "sent", progress: 1 })
    } catch (error) {
      one({ state: "failed", error: (error as Error).message })
    }
  }

  /** One destination's send; it never rejects, so one failing destination never stops the others. */
  const sendTo = async (run: number, target: Destination, chosen: File[], count: number, laterSends: LaterSends) => {
    const each = (change: Partial<Upload>) => Array.from({ length: count }, () => change)
    const waits = isOfflineComputer(target)
    const holderId = waits && !storedFor(target) ? holder?.id : ""
    const progress = (transferredBytes: number, filesDone: number) => {
      update(run, fileStates(chosen, transferredBytes, filesDone))
      setRuns((current) => current.map((entry, at) => (at === run ? { ...entry, sent: transferredBytes } : entry)))
    }
    update(run, each({ state: "sending" }))
    if (inbox) {
      const place = waits ? { id: target.id, label: target.label, holderId } : target
      await Promise.all(inbox.files.map((file, index) => sendOne(run, index, file, target, place)))
      return
    }
    try {
      if (target.kind === "phone" && chosen.some(isFolder))
        throw new Error("The phone app receives files, not folders. Send a zip of it.")
      if (waits) {
        const { id, label } = target
        const send = laterSends.get(carrierFor(target).id)!({ id, label, holderId: holderId ?? "" }, progress)
        cancels.current.push(send.cancel)
        await send.done
      } else {
        // One connection per machine; it takes the files in batches, one after another, shown as one list.
        const upload = uploadToInbox(
          target.kind === "phone" ? holder! : target.machine,
          workspace?.id ?? "personal",
          chosen,
          ({ transferredBytes, filesDone }) => progress(transferredBytes, filesDone),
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
    if (!ready || !items.length) return
    const targets = selected
    setRuns(
      targets.map((destination) => ({
        destination,
        holder: isOfflineComputer(destination)
          ? storedFor(destination)
            ? ""
            : holder?.alias
          : (inbox?.machine.alias ?? holder?.alias),
        started: performance.now(),
        uploads: items.map((file) => ({ file, progress: 0, state: "waiting" })),
      })),
    )
    // One upload to each machine that sends to computers that are offline, however many those are.
    const laterSends: LaterSends = new Map()
    if (!inbox)
      for (const from of new Set(later.map(carrierFor))) {
        const computers = later.filter((entry) => carrierFor(entry) === from).length
        laterSends.set(from.id, sendForLater(from, workspace?.id ?? "personal", chosen, computers))
      }
    const send = (entry: Destination, run: number) => sendTo(run, entry, chosen, items.length, laterSends)
    // The machine that has an Inbox file sends it itself, a few at a time, and only what it was asked for goes on when the
    // page closes: it is asked for all at once.
    if (inbox) await Promise.all(targets.map(send))
    else await sendToEach(targets, takenBy, async (entry, run) => (closed.current ? undefined : send(entry, run)))
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: fileKeys.inboxes }),
      // Files that wait for a computer are listed under Transfers.
      later.length > 0 && queryClient.invalidateQueries({ queryKey: fileKeys.requests(workspace?.id ?? "") }),
      // A phone's row and page say what waits for it.
      phones.length > 0 && queryClient.invalidateQueries({ queryKey: ["machines"] }),
    ])
  }
  const startFiles = (chosen: File[]) => start(chosen, chosen)
  const startInbox = () => void (inbox && start(inbox.files, []))

  // Files dropped on the page start as soon as there's a machine to take them.
  const started = useRef(false)
  useEffect(() => {
    if (!initialFiles?.length || started.current || !ready) return
    started.current = true
    void startFiles(initialFiles)
  })

  const busy = runs.some((run) => run.uploads.some((entry) => entry.state === "waiting" || entry.state === "sending"))
  const several = runs.length > 1
  // Dropped files wait in the drop zone until a machine is chosen (then the effect above sends them).
  const waiting = initialFiles?.length ?? 0
  const close = () => {
    closed.current = true
    cancels.current.forEach((cancel) => cancel())
    onClose()
  }

  return (
    <Dialog open onOpenChange={(next) => !next && close()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle className={cn(inbox && "truncate pr-8")}>
            {inbox ? `Send ${inboxNames(inbox.files)}` : "Send files"}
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
              canCarry={Boolean(carrier)}
              onAdd={(added) => setPicked([...ids, ...added])}
              onRemove={(id) => setPicked(ids.filter((entry) => entry !== id))}
            />
            {!inbox && (
              <FileDropZone
                disabled={!ready}
                title={waiting ? `${files(waiting)} waiting` : undefined}
                hint={waiting ? "They send once you choose a machine" : undefined}
                onFiles={(chosen) => void startFiles(chosen)}
              />
            )}
            {!inbox && !waiting && <ChooseFolder disabled={!ready} onFolder={(folder) => void startFiles([folder])} />}
            {needsHolder && known && holder && (
              <Field className="gap-1.5">
                <FieldLabel>Machine that keeps the files until then</FieldLabel>
                <Choice
                  field
                  min={1}
                  name="files-phone-holder"
                  title="Machine that keeps the files"
                  value={holder.id}
                  options={keeperOptions.map((entry) => ({ value: entry.id, label: entry.alias }))}
                  onChange={setHolderId}
                />
              </Field>
            )}
            <SendNote
              selected={selected}
              usable={usable.length > 0}
              pending={pending}
              phoneHolder={inbox?.machine.alias ?? holder?.alias}
              later={{
                offline: later,
                known,
                failed: keepers.find((query) => query.error)?.error?.message,
                holder: holder?.alias,
                stored: later.length > 0 && !unkept.length,
                notAllowed: unkept.some((list) => list.not_allowed),
              }}
            />
            {inbox && (
              <DialogFooter>
                <Button variant="secondary" size="lg" onClick={onClose}>
                  Cancel
                </Button>
                <Button size="lg" onClick={startInbox} disabled={!ready}>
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

/** Computers that are offline, and what keeps their files until they are back. */
type Later = {
  offline: Destination[]
  known: boolean
  failed?: string
  holder?: string
  stored: boolean
  notAllowed: boolean
}

function laterNote({ offline, known, failed, holder, stored, notAllowed }: Later) {
  const [first] = offline
  const names = offline.length === 1 ? `${first.label} is` : "Some computers are"
  const back = offline.length === 1 ? `${first.label} is back` : "they are back"
  if (failed) return `${names} offline. ${failed}`
  if (!known) return
  if (stored) return `${names} offline. The files wait in storage for up to 30 days and arrive when ${back}.`
  if (holder)
    return `${names} offline. ${holder} keeps the files, encrypted, for up to 7 days and sends them when ${back}. ${holder} must be on at that time.`
  return notAllowed
    ? `${names} offline, and the team’s policy (hold_files) doesn’t let another machine keep the files. Send when ${back}.`
    : `${names} offline, and no machine that is on can keep the files. Turn on a machine signed in to pb, or send when ${back}.`
}

/** What will happen to the files: where they land, or what a closed phone or an offline computer needs to get them. */
function SendNote({
  selected,
  usable,
  pending,
  phoneHolder: holder,
  later,
}: {
  selected: Destination[]
  usable: boolean
  pending: boolean
  phoneHolder?: string
  later: Later
}) {
  const closed = selected.filter((entry) => entry.kind === "phone" && !entry.online)
  const text = !selected.length
    ? pending || usable
      ? undefined
      : "No machine can receive files right now. Bring a computer online to send."
    : closed.length && holder
      ? `${closed.length === 1 ? `${closed[0].label} is` : "Some phones are"} offline. ${holder} keeps the files for up to 7 days and hands them over when you open Paperboat there. ${holder} must be on at that time.`
      : selected.length === 1 && selected[0].kind === "machine" && !later.offline.length
        ? `Files land in ${selected[0].machine.platform === "darwin" ? "~/Paperboat/Inbox" : "Downloads/Paperboat"} on ${selected[0].label}, unless another folder was chosen there.`
        : undefined
  return [text, later.offline.length > 0 && laterNote(later)].map(
    (line, index) =>
      line && (
        <p key={index} className="text-xs text-muted-foreground">
          {line}
        </p>
      ),
  )
}
