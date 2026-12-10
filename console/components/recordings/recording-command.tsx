"use client"

import { useQuery } from "@tanstack/react-query"
import { useSyncExternalStore } from "react"
import { subscribeVaultLock, vaultUnlocked } from "@/lib/envvault/crypto"
import { openRecordingCommand, type Recording, type RecordingCommandKeys } from "@/lib/recordings"

/**
 * An exec recording's command line. It is end-to-end encrypted, so it is opened in the vault worker only while the
 * vault is unlocked, the same gate as playback; locking drops the opened text (unlocked is part of the key, gcTime 0).
 */
export function RecordingCommand({ recording, keys, className }: { recording: Recording; keys?: RecordingCommandKeys; className?: string }) {
  const unlocked = useSyncExternalStore(subscribeVaultLock, vaultUnlocked, () => false)
  const command = useQuery({
    queryKey: ["recording-command", recording.id, recording.key_generation, recording.command_sealed, keys?.viewer_key, unlocked],
    queryFn: () => openRecordingCommand(recording, keys ?? {}),
    // Without the list's key copy (no copy of the key held) the command cannot be opened: it stays "failed".
    enabled: unlocked && Boolean(recording.command_sealed && keys?.viewer_key),
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
  })
  if (!recording.command_sealed) return null
  return <CommandText unlocked={unlocked} command={command.data} failed={command.isError || !keys?.viewer_key} className={className} />
}

/** What shows for the command in each state. Plain text only: React escapes it, never HTML. */
export function CommandText({
  unlocked,
  command,
  failed,
  className = "",
}: {
  unlocked: boolean
  command?: string
  failed?: boolean
  className?: string
}) {
  const state = !unlocked ? "locked" : failed ? "failed" : command === undefined ? "opening" : "open"
  if (state !== "open")
    return (
      <span className={`block truncate text-muted-foreground ${className}`} data-recording-command={state}>
        {state === "locked" ? "Unlock to see command" : state === "failed" ? "Command unavailable" : "Opening command…"}
      </span>
    )
  return (
    <span className={`block truncate font-mono ${className}`} title={command} data-recording-command={state}>
      {command}
    </span>
  )
}
