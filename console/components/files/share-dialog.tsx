"use client"

import { FileIcon, FolderIcon, UploadSimpleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"
import { useMachines, useWorkspace, type Machine } from "@/lib/api"
import { inboxNames, shareInboxFiles, pickHost, shareNewFile, type InboxFile } from "@/lib/files"
import { formatBytes } from "@/lib/format"
import { opensInBrowser } from "@/lib/tunnels"
import { cn } from "@/lib/utils"
import { Choice } from "@/components/choice"
import { canUpload } from "@/components/files/destinations"
import {
  AudienceChoice,
  audienceOf,
  modeFor,
  useBrowserGated,
  type Audience,
  type Mode,
} from "@/components/tunnels/free-browser-gate"
import { canTunnel } from "@/components/tunnels/machine-choice"
import { Starting } from "@/components/tunnels/starting"
import { ChooseFolder } from "@/components/files/choose-folder"
import { droppedFiles, isFolder } from "@/lib/folder-upload"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/*
 * Share a file or folder as a link (like Vercel's drop.new), from the Files page: a new file dropped here, or one
 * already in a machine's Inbox ("Share link" in its row menu). The machine, who can open it and when it ends
 * are filled-in rows above the drop zone, so dropping is the only step. The links are temporary tunnels, so they stay
 * listed under Tunnels.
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
// A machine hosts a share when it can run tunnels, receive files and carry the terminal connection the upload rides.
const destinationsOf = (machines: Machine[]): Destination[] =>
  machines
    .filter((machine) => canTunnel(machine) && canUpload(machine))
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
  /** Files and folders already in this machine's Inbox, all in one link. */
  | { kind: "inbox"; machine: Pick<Machine, "id" | "alias">; files: InboxFile[] }

export function ShareFileButton({ machine }: { machine?: Machine }) {
  const [open, setOpen] = useShellState("files/share-dialog.tsx:open", false)
  return (
    <>
      <Button variant="secondary" size="lg" onClick={() => setOpen(true)}>
        <UploadSimpleIcon data-icon="inline-start" />
        Share a file or folder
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
  // The workspace's default for new tunnels, which a shared file's link is; it closes for a workspace not known yet.
  const [chosenAccess, setAudience] = useShellState<Audience | undefined>("files/share-dialog.tsx:access", undefined)
  const gated = useBrowserGated()
  const usual = workspace?.default_access.tunnels ?? "private"
  const audience = chosenAccess ?? audienceOf(usual, gated)
  const [hours, setHours] = useShellState("files/share-dialog.tsx:hours", 24)
  const [shared, setShared] = useShellState<Shared>("files/share-dialog.tsx:shared")
  const cancel = useRef<() => void>(undefined)
  const done = (next: Shared) => {
    setShared(next)
    void queryClient.invalidateQueries({ queryKey: ["tunnels"] })
  }
  const settings = { access: modeFor[audience], audience, gated, hours, setAudience, setHours }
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
          <DialogTitle>
            {source.kind === "inbox" ? `Share ${inboxNames(source.files)}` : "Share a file or folder"}
          </DialogTitle>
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

type Settings = {
  access: Mode
  audience: Audience
  gated: boolean
  hours: number
  setAudience: (value: Audience) => void
  setHours: (value: number) => void
}

/** One choice, labelled above like every dialog's fields. */
function Setting({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <Field className="min-w-0 gap-1.5">
      <FieldLabel>{label}</FieldLabel>
      {children}
    </Field>
  )
}

/** Who can open it and when it ends: the two defaults both kinds of share have. */
function SettingsRows({ settings }: { settings: Settings }) {
  const teamDefault = useWorkspace()?.default_access.tunnels === "team"
  return (
    <div className="grid grid-cols-[minmax(0,1fr)_minmax(0,9rem)] gap-3">
      <Setting label="Who can open it">
        <AudienceChoice
          field
          name="share-file"
          value={settings.audience}
          gated={settings.gated}
          onChange={settings.setAudience}
          team={teamDefault}
        />
      </Setting>
      <Setting label="Ends">
        <Choice
          field
          name="share-file-ends"
          title="Ends"
          value={String(settings.hours)}
          options={lifetimes.map(({ hours, label }) => ({ value: String(hours), label }))}
          onChange={(value) => settings.setHours(Number(value))}
        />
      </Setting>
    </div>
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
  const [first, ...more] = source.files
  const listed = more.length > 0 || Boolean(first.folder)
  const opens = listed || opensInBrowser({ name: first.name, type: "" })
  const share = useMutation({
    mutationFn: () =>
      shareInboxFiles(
        source.machine.id,
        source.files.map((file) => file.id),
        {
          access: settings.access,
          hours: settings.hours,
          workspace: workspace?.id ?? "personal",
        },
      ),
    onSuccess: (id) =>
      onShared({
        id,
        hostName: source.machine.alias,
        name: inboxNames(source.files),
        opens,
      }),
  })
  return (
    <>
      <SettingsRows settings={settings} />
      <p className="text-xs text-muted-foreground">
        {listed
          ? "It opens as a page that lists the files and downloads them all as a zip. Hidden files are left out."
          : opens
            ? "It opens in the browser."
            : "It downloads when opened."}{" "}
        {source.machine.alias} serves it while the link lasts.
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
        onShared({ id, hostName: destination.label, name: next.name, opens: isFolder(next) || opensInBrowser(next) })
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

  const Icon = file && isFolder(file) ? FolderIcon : FileIcon
  if (file)
    return (
      <div className="flex flex-col gap-3 py-2">
        <div className="flex min-w-0 items-center gap-3 rounded-lg bg-surface p-3 text-sm">
          <Icon className="size-5 shrink-0 text-muted-foreground" />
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
      <div className="flex flex-col gap-4">
        <Setting label="Machine">
          <Choice
            field
            name="share-file-machine"
            title="Machine"
            min={1}
            label={
              destination?.label ?? (machines.isPending ? "Loading…" : (source.machine?.alias ?? "No machine online"))
            }
            value={destination ? destinationValue(destination) : ""}
            options={destinations.map((entry) => ({ value: destinationValue(entry), label: entry.label }))}
            onChange={setChosen}
          />
        </Setting>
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
          droppedFiles(event.dataTransfer).then(([dropped]) => dropped && start(dropped), setError)
        }}
        className={cn(
          "flex h-44 flex-col items-center justify-center gap-2 rounded-lg border border-dashed border-input bg-surface text-sm transition-colors outline-none hover:border-ring/60 focus-visible:ring-2 focus-visible:ring-ring/30 disabled:pointer-events-none disabled:opacity-50",
          over && "border-ring bg-ring/5",
        )}
      >
        <UploadSimpleIcon className="size-5 text-muted-foreground" />
        <span className="font-medium">{over ? "Drop to share" : "Drop a file or folder here"}</span>
        <span className="text-xs text-muted-foreground">or click to choose a file</span>
      </button>
      <ChooseFolder disabled={!destination} onFolder={start} />
      {error ? (
        <p className="text-sm text-destructive">
          <ErrorMessage error={error} />
        </p>
      ) : (
        <p className="text-xs text-muted-foreground">
          {destination
            ? "A folder opens as a page that lists its files. Web pages, Markdown, PDFs and images open in the browser; other files download."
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
