"use client"

import { PencilSimpleIcon, ShareNetworkIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useMemo, useState } from "react"
import { ApiError, useMachine } from "@/lib/api"
import { formatBytes } from "@/lib/format"
import { formatDuration, recordingMessage } from "@/lib/recordings"
import { ownReplay, useRecordingReplay, type OwnReplay, type ReplayLoad } from "@/lib/recordings-replay"
import { cn } from "@/lib/utils"
import { EnvUnlock } from "@/components/environment/env-unlock"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { Player } from "@/components/recordings/player"
import {
  RenameRecordingDialog,
  useRecordingNames,
  useRecordingTitle,
  useVaultUnlocked,
} from "@/components/recordings/recording-names"
import { ShareRecordingDialog } from "@/components/recordings/share-recording"
import { Button } from "@/components/button"
import { ErrorMessage } from "@/components/error-reference"
import { Time } from "@/components/time"

/** /recordings/<id>: loads the recording, then plays it in the terminal renderer, read-only. */
export function RecordingPlayer({ id }: { id: string }) {
  const unlocked = useVaultUnlocked()
  const [attempt, setAttempt] = useState(0)
  const source = useMemo(() => ownReplay(id), [id])
  const load = useRecordingReplay(source, attempt, unlocked)
  if (unlocked && load.phase === "ready") return <Replayed {...load} />
  return (
    <Page crumb="Recording" phase={unlocked ? load.phase : "locked"}>
      {!unlocked ? (
        <EnvUnlock reason="Recordings are encrypted. Enter your environment password to play this one." />
      ) : load.phase === "failed" ? (
        <ReplayError error={load.error} retry={() => setAttempt(attempt + 1)} />
      ) : (
        load.phase === "loading" && (
          <p className="py-12 text-center text-sm text-muted-foreground" data-recording-loading>
            {load.total
              ? `Loading the recording… ${formatBytes(load.received)} of ${formatBytes(load.total)}`
              : "Opening the recording…"}
          </p>
        )
      )}
    </Page>
  )
}

function Page({ crumb, phase, children }: { crumb: string; phase: string; children: React.ReactNode }) {
  return (
    <>
      <PageHeader>
        <CrumbLink href="/terminals?view=recordings">Recordings</CrumbLink>
        <Crumb>{crumb}</Crumb>
      </PageHeader>
      <main
        className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-4 px-4 py-6 md:px-8 md:py-8"
        data-recording-phase={phase}
      >
        {children}
      </main>
    </>
  )
}

/** The loaded recording: its name, what ran, on which machine, when and how long, and the player. */
function Replayed({ cast, answer }: Extract<ReplayLoad<OwnReplay>, { phase: "ready" }>) {
  const recording = { ...answer, id: answer.recording_id }
  const machineId = answer.machine_id
  const [sharing, setSharing] = useState(false)
  const [renamed, setRenamed] = useState<string>()
  const [renaming, setRenaming] = useState(false)
  const opened = useRecordingNames(recording, answer)
  // An exec's whole command line is in the recording itself; the sealed one may be cut.
  const names = { ...opened, ...(renamed && { name: renamed }), ...(cast.exec && { command: cast.exec.command }) }
  const { title, ran, code } = useRecordingTitle(recording.kind, new Date(cast.started).toISOString(), names)
  const found = useMachine(machineId)
  const machine = found.data
  return (
    <Page crumb={title} phase="ready">
      <div className="flex flex-col gap-1" data-recording-exec={cast.exec ? "" : undefined}>
        <div className="group/title flex min-w-0 items-center gap-1">
          <h1
            className={cn("min-w-0 truncate text-base font-medium", code && "font-mono text-sm")}
            title={title}
            data-recording-title="open"
          >
            {title}
          </h1>
          <Button
            variant="ghost"
            size="icon-lg"
            aria-label="Rename"
            onClick={() => setRenaming(true)}
            className="text-muted-foreground opacity-0 transition-opacity group-hover/title:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"
          >
            <PencilSimpleIcon className="size-4" />
          </Button>
          <Button variant="outline" size="lg" onClick={() => setSharing(true)} className="ml-auto">
            <ShareNetworkIcon data-icon="inline-start" />
            Share
          </Button>
        </div>
        <p className="flex flex-wrap gap-x-1.5 text-sm text-muted-foreground">
          <span>
            {machine ? (
              <Link
                href={`/machines/${encodeURIComponent(machineId)}`}
                className="hover:text-foreground hover:underline"
              >
                {machine.alias}
              </Link>
            ) : (
              found.isError && "On a removed machine"
            )}
            {cast.exec?.runAs && ` as ${cast.exec.runAs}`}
          </span>
          <span aria-hidden>·</span>
          <Time iso={new Date(cast.started).toISOString()} relative />
          <span aria-hidden>·</span>
          <span>{formatDuration(cast.duration)}</span>
          {answer.exit_code != null && <span>· exit {answer.exit_code}</span>}
        </p>
        {ran && (
          <p className="truncate font-mono text-code text-muted-foreground" title={ran} data-recording-command="open">
            {ran}
          </p>
        )}
      </div>
      <Player cast={cast} />
      {sharing && <ShareRecordingDialog id={recording.id} title={title} onClose={() => setSharing(false)} />}
      {renaming && (
        <RenameRecordingDialog
          recording={recording}
          keys={answer}
          names={names}
          onClose={() => setRenaming(false)}
          onRenamed={setRenamed}
        />
      )}
    </Page>
  )
}

/** Each failure says what happened and offers the one step that can help. */
function ReplayError({ error, retry }: { error: unknown; retry: () => void }) {
  const code = error instanceof ApiError ? error.code : ""
  // Waiting fixes these: the machine comes back, a link is re-issued, the connection is retried.
  const retryable =
    [
      "machine_unavailable",
      "credential_expired",
      "connection_lost",
      "connection_failed",
      "recordings_unavailable",
      "too_many_pending",
      "network",
      "timeout",
    ].includes(code) || !code
  return (
    <div
      className="flex flex-col items-center gap-3 py-12 text-center text-sm text-muted-foreground"
      data-recording-error={code || "failed"}
    >
      <p>
        <ErrorMessage error={error} message={recordingMessage(error)} />
      </p>
      {retryable && (
        <Button variant="outline" onClick={retry}>
          Retry
        </Button>
      )}
    </div>
  )
}
