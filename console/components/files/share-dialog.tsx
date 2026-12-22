"use client"

import { FileIcon, UploadSimpleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useEffect, useId, useRef, useState } from "react"
import { useMachines, useWorkspace, type Machine } from "@/lib/api"
import { shareInboxFile, pickHost, shareNewFile, type InboxFile } from "@/lib/files"
import { formatBytes } from "@/lib/format"
import { opensInBrowser } from "@/lib/tunnels"
import { cn } from "@/lib/utils"
import { canUpload } from "@/components/files/destinations"
import { audiences, upgradeHref, useBrowserGated, type Mode } from "@/components/tunnels/free-browser-gate"
import { canPreview } from "@/components/tunnels/machine-choice"
import { Starting } from "@/components/tunnels/new-preview"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { NativeSelect } from "@/components/native-select"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/*
 * Share a file as a link (like Vercel's drop.new), from the Files page: a new file dropped here, or one
 * already in a machine's Inbox ("Share link" in its row menu). The machine, who can open it and when it ends
 * are filled-in rows above the drop zone, so dropping is the only step. The links are previews, so they stay
 * listed on the Previews page.
 */

const lifetimes = [
  { hours: 1, label: "In 1 hour" },
  { hours: 8, label: "In 8 hours" },
  { hours: 24, label: "In 24 hours" },
]

/**
 * Where a new file is hosted. Machines today; "Team storage" will be one more kind in this list, with its own
 * entry in `host` below (the compiler asks for it) and nothing else changing in the dialog.
 */
type Destination = { kind: "machine"; id: string; label: string }
const destinationValue = (destination: Destination) => `${destination.kind}:${destination.id}`
// A machine hosts a share when it can serve previews, receive files and carry the terminal connection the upload rides.
const destinationsOf = (machines: Machine[]): Destination[] =>
  machines
    .filter((machine) => canPreview(machine) && canUpload(machine))
    .map((machine) => ({ kind: "machine", id: machine.id, label: machine.alias }))

type HostInput = { file: File; workspace: string; access: Mode; hours: number }
const host: Record<
  Destination["kind"],
  (
    destination: Destination,
    input: HostInput,
    onProgress: (fraction: number) => void,
  ) => ReturnType<typeof shareNewFile>
> = {
  machine: (destination, input, onProgress) => shareNewFile({ ...input, machine: destination }, onProgress),
}

const rememberedKey = "paperboat:share-file-destination"
function rememberedDestination(): string | null {
  try {
    return localStorage.getItem(rememberedKey)
  } catch {
    return null
  }
}
function rememberDestination(value: string) {
  try {
    localStorage.setItem(rememberedKey, value)
  } catch {
    // Blocked storage: the next share starts from the default destination.
  }
}

export type ShareSource =
  /** A new file: dropped or chosen in the dialog, or `file` already in hand. `machine` is the page's machine, if any. */
  | { kind: "upload"; machine?: Machine; file?: File }
  /** A file already in this machine's Inbox. */
  | { kind: "inbox"; machine: Pick<Machine, "id" | "alias">; file: InboxFile }

export function ShareFileButton({ machine }: { machine?: Machine }) {
  const [open, setOpen] = useShellState("files/share-dialog.tsx:open", false)
  return (
    <>
      <Button variant="secondary" size="lg" onClick={() => setOpen(true)}>
        <UploadSimpleIcon data-icon="inline-start" />
        Share a file
      </Button>
      {open && <ShareDialog source={{ kind: "upload", machine }} onClose={() => setOpen(false)} />}
    </>
  )
}

type Shared = { id: string; hostName: string; name: string; opens: boolean }

/** The one share dialog: the same rows of defaults and the same going-live step for a new file and an Inbox file. */
export function ShareDialog({ source, onClose }: { source: ShareSource; onClose: () => void }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  // The workspace's default for new previews, which a shared file is; it closes for a workspace not known yet.
  const [chosenAccess, setAccess] = useShellState<Mode | undefined>("files/share-dialog.tsx:access", undefined)
  const access = chosenAccess ?? workspace?.default_access.previews ?? "private"
  const [hours, setHours] = useShellState("files/share-dialog.tsx:hours", 24)
  const [shared, setShared] = useShellState<Shared>("files/share-dialog.tsx:shared")
  const cancel = useRef<() => void>(undefined)
  const done = (next: Shared) => {
    setShared(next)
    void queryClient.invalidateQueries({ queryKey: ["previews"] })
  }
  const settings = { access, hours, setAccess, setHours }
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
          <DialogTitle>{source.kind === "inbox" ? `Share ${source.file.name}` : "Share a file"}</DialogTitle>
        </DialogHeader>
        {shared ? (
          <Starting
            id={shared.id}
            machineName={shared.hostName}
            label={shared.name}
            note={shared.opens ? "Opens in the browser." : "Downloads when opened."}
            onDone={onClose}
          />
        ) : source.kind === "upload" ? (
          <UploadBody
            source={source}
            settings={settings}
            onShared={done}
            registerCancel={(fn) => (cancel.current = fn)}
          />
        ) : (
          <InboxBody source={source} settings={settings} onShared={done} onCancel={onClose} />
        )}
      </DialogContent>
    </Dialog>
  )
}

type Settings = { access: Mode; hours: number; setAccess: (value: Mode) => void; setHours: (value: number) => void }

/** One choice: its name, then a field like the other share dialogs', on one line at every width. */
function Row({ label, ...select }: { label: string } & React.ComponentProps<typeof NativeSelect>) {
  const id = useId()
  return (
    <Field orientation="horizontal">
      <FieldLabel htmlFor={id} className="w-28 flex-none!">
        {label}
      </FieldLabel>
      <NativeSelect id={id} className="min-w-0 flex-1" {...select} />
    </Field>
  )
}

/** Who can open it and when it ends: the two defaults both kinds of share have. */
function SettingsRows({ settings }: { settings: Settings }) {
  const gated = useBrowserGated()
  const teamDefault = useWorkspace()?.default_access.previews === "team"
  const options = audiences(gated)
  // People open a file in a browser, where a gated public link admits only its owner; the detail names what else passes.
  if (gated) options.public.label = "Only you"
  return (
    <>
      <Row label="Who can open it" value={settings.access} onChange={(event) => settings.setAccess(event.target.value as Mode)}>
        {gated && <option disabled>Anyone with the link (Pro or your own edge)</option>}
        <option value="public">{options.public.label}</option>
        <option value="private">{options.private.label}</option>
        {(teamDefault || settings.access === "team") && <option value="team">{options.team.label}</option>}
      </Row>
      <Row label="Ends" value={settings.hours} onChange={(event) => settings.setHours(Number(event.target.value))}>
        {lifetimes.map(({ hours, label }) => (
          <option key={hours} value={hours}>
            {label}
          </option>
        ))}
      </Row>
      <p className="text-xs text-muted-foreground">
        {options[settings.access].detail}
        {gated && (
          <>
            {" "}
            <Link href={upgradeHref(undefined)} className="text-foreground underline underline-offset-4">
              Upgrade
            </Link>{" "}
            to let anyone open it.
          </>
        )}
      </p>
    </>
  )
}

function InboxBody({
  source,
  settings,
  onShared,
  onCancel,
}: {
  source: Extract<ShareSource, { kind: "inbox" }>
  settings: Settings
  onShared: (shared: Shared) => void
  onCancel: () => void
}) {
  const workspace = useWorkspace()
  const share = useMutation({
    mutationFn: () =>
      shareInboxFile(source.machine.id, source.file.id, {
        access: settings.access,
        hours: settings.hours,
        workspace: workspace?.id ?? "personal",
      }),
    onSuccess: (id) =>
      onShared({
        id,
        hostName: source.machine.alias,
        name: source.file.name,
        opens: opensInBrowser({ name: source.file.name, type: "" }),
      }),
  })
  const opens = opensInBrowser({ name: source.file.name, type: "" })
  return (
    <>
      <div className="flex flex-col gap-2">
        <SettingsRows settings={settings} />
      </div>
      <p className="text-xs text-muted-foreground">
        {opens ? "It opens in the browser." : "It downloads when opened."} {source.machine.alias} serves it while the
        link lasts.
      </p>
      {share.isError && (
        <p className="text-sm text-destructive">
          <ErrorMessage error={share.error} />
        </p>
      )}
      <DialogFooter>
        <Button variant="secondary" size="lg" onClick={onCancel} disabled={share.isPending}>
          Cancel
        </Button>
        <Button size="lg" onClick={() => share.mutate()} disabled={share.isPending}>
          {share.isPending ? "Creating…" : "Create link"}
        </Button>
      </DialogFooter>
    </>
  )
}

function UploadBody({
  source,
  settings,
  onShared,
  registerCancel,
}: {
  source: Extract<ShareSource, { kind: "upload" }>
  settings: Settings
  onShared: (shared: Shared) => void
  registerCancel: (cancel: (() => void) | undefined) => void
}) {
  const workspace = useWorkspace()
  const machines = useMachines(true)
  const destinations = destinationsOf(machines.data ?? [])
  const [chosen, setChosen] = useShellState<string | null>("files/share-dialog.tsx:chosen", () =>
    source.machine ? `machine:${source.machine.id}` : rememberedDestination(),
  )
  const destination = pickHost(destinations, (entry) => destinationValue(entry) === chosen, Boolean(source.machine))
  const [file, setFile] = useShellState<File>("files/share-dialog.tsx:file")
  const [progress, setProgress] = useState(0)
  const [error, setError] = useState<Error>()
  const cancel = useRef<() => void>(undefined)
  const inputRef = useRef<HTMLInputElement>(null)
  const [over, setOver] = useState(false)

  const start = (next: File) => {
    if (!destination) return
    setFile(next)
    setError(undefined)
    setProgress(0)
    rememberDestination(destinationValue(destination))
    const upload = host[destination.kind](
      destination,
      { file: next, workspace: workspace?.id ?? "personal", access: settings.access, hours: settings.hours },
      setProgress,
    )
    cancel.current = upload.cancel
    registerCancel(upload.cancel)
    upload.done.then(
      (id) => {
        registerCancel(undefined)
        onShared({ id, hostName: destination.label, name: next.name, opens: opensInBrowser(next) })
      },
      (failure: Error) => {
        registerCancel(undefined)
        setFile(undefined)
        setError(failure)
      },
    )
  }

  // A file in hand (dropped on a page) starts as soon as there's somewhere to host it.
  const started = useRef(false)
  useEffect(() => {
    if (!source.file || started.current || !destination) return
    started.current = true
    start(source.file)
  })

  if (file)
    return (
      <div className="flex flex-col gap-3 py-2">
        <div className="flex min-w-0 items-center gap-3 rounded-lg bg-surface p-3 text-sm">
          <FileIcon className="size-5 shrink-0 text-muted-foreground" />
          <span className="min-w-0 flex-1 truncate font-medium">{file.name}</span>
          <span className="shrink-0 text-xs text-muted-foreground tabular-nums">{formatBytes(file.size)}</span>
        </div>
        <div className="h-1.5 overflow-hidden rounded-full bg-muted">
          <div className="h-full bg-primary transition-[width]" style={{ width: `${Math.round(progress * 100)}%` }} />
        </div>
        <div className="flex items-center justify-between text-xs text-muted-foreground">
          <span role="status">
            {progress < 1
              ? `Sending to ${destination?.label ?? "the machine"}… ${Math.round(progress * 100)}%`
              : "Going live…"}
          </span>
          <button
            type="button"
            onClick={() => cancel.current?.()}
            className="underline-offset-4 hover:text-foreground hover:underline"
          >
            Cancel
          </button>
        </div>
      </div>
    )

  return (
    <>
      {/* The defaults, each changeable in place; dropping is the only required step. */}
      <div className="flex flex-col gap-2">
        <Row
          label="Machine"
          value={destination ? destinationValue(destination) : ""}
          disabled={!destination}
          onChange={(event) => setChosen(event.target.value)}
        >
          {!destination && (
            <option value="">{machines.isPending ? "Loading…" : (source.machine?.alias ?? "No machine online")}</option>
          )}
          {destinations.map((entry) => (
            <option key={entry.id} value={destinationValue(entry)}>
              {entry.label}
            </option>
          ))}
        </Row>
        <SettingsRows settings={settings} />
      </div>
      <button
        type="button"
        data-file-drop
        disabled={!destination}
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
          const dropped = event.dataTransfer.files[0]
          if (dropped) start(dropped)
        }}
        className={cn(
          "flex h-44 flex-col items-center justify-center gap-2 rounded-lg border border-dashed border-input bg-surface text-sm transition-colors outline-none hover:border-ring/60 focus-visible:ring-2 focus-visible:ring-ring/30 disabled:pointer-events-none disabled:opacity-50",
          over && "border-ring bg-ring/5",
        )}
      >
        <UploadSimpleIcon className="size-5 text-muted-foreground" />
        <span className="font-medium">{over ? "Drop to share" : "Drop a file here"}</span>
        <span className="text-xs text-muted-foreground">or click to choose</span>
      </button>
      {error ? (
        <p className="text-sm text-destructive">
          <ErrorMessage error={error} />
        </p>
      ) : (
        <p className="text-xs text-muted-foreground">
          {destination
            ? "Web pages, Markdown, PDFs and images open in the browser; other files download."
            : source.machine
              ? `${source.machine.alias} cannot host files right now. Bring it online to share.`
              : "No machine can host files right now. Bring a machine online to share."}
        </p>
      )}
      <input
        ref={inputRef}
        type="file"
        hidden
        onChange={(event) => {
          const chosenFile = event.currentTarget.files?.[0]
          event.currentTarget.value = ""
          if (chosenFile) start(chosenFile)
        }}
      />
    </>
  )
}
