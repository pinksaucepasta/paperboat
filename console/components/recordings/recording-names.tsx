"use client"

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useState, useSyncExternalStore } from "react"
import { EnvUnlock } from "@/components/environment/env-unlock"
import { ErrorMessage } from "@/components/error-reference"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { subscribeVaultLock, vaultUnlocked } from "@/lib/envvault/crypto"
import {
  openRecordingNames,
  recordingKinds,
  recordingMessage,
  recordingNameProblem,
  recordingTitle,
  renameRecording,
  type RecordingKeys,
  type RecordingNames,
  type SealedNames,
} from "@/lib/recordings"
import { useTimeFormat } from "@/lib/use-time-format"

export const useVaultUnlocked = () => useSyncExternalStore(subscribeVaultLock, vaultUnlocked, () => false)

/**
 * A recording's name and what ran in it. Both are end-to-end encrypted, so they are opened in the vault worker only
 * while the vault is unlocked, the same gate as playback; locking drops them (unlocked is part of the key, gcTime 0).
 */
export function useRecordingNames(recording: SealedNames, keys?: RecordingKeys): RecordingNames | undefined {
  const unlocked = useVaultUnlocked()
  const names = useQuery({
    queryKey: [
      "recording-names",
      recording.id,
      recording.key_generation,
      recording.name_sealed,
      recording.command_sealed,
      keys?.viewer_key,
      unlocked,
    ],
    queryFn: () => openRecordingNames(recording, keys ?? {}),
    enabled: unlocked && Boolean((recording.name_sealed || recording.command_sealed) && keys?.viewer_key),
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
  })
  return names.data
}

/**
 * What a recording is called: its name, else what ran in it, else its kind and the second it started, so two never
 * read the same. Plain text only: React escapes it, never HTML.
 */
export function useRecordingTitle(kind: SealedNames["kind"], startedAt: string, names?: RecordingNames) {
  const { date } = useTimeFormat()
  const { title, ran } = recordingTitle(names)
  return {
    title: title ?? `${recordingKinds[kind]} ${date(startedAt, "moment")}`,
    ran,
    code: Boolean(title) && !names?.name && kind === "exec",
  }
}

type Rename = {
  recording: SealedNames
  keys: RecordingKeys
  names?: RecordingNames
  onClose: () => void
  onRenamed?: (name: string) => void
}

/** Renaming seals the new name with the recording key, so a locked vault is opened here first. */
export function RenameRecordingDialog(rename: Rename) {
  const unlocked = useVaultUnlocked()
  if (unlocked && rename.names) return <RenameForm {...rename} />
  return (
    <Dialog open onOpenChange={(next) => !next && rename.onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Rename recording</DialogTitle>
        </DialogHeader>
        {!unlocked && <EnvUnlock title="Names are encrypted. Enter your environment password to change this one." />}
      </DialogContent>
    </Dialog>
  )
}

function RenameForm({ recording, keys, names, onClose, onRenamed }: Rename) {
  const current = names?.name ?? ""
  const queryClient = useQueryClient()
  const [name, setName] = useState(current)
  const final = name.trim()
  const problem = recordingNameProblem(final)
  const save = useMutation({
    mutationFn: () => renameRecording(recording, keys, final),
    onSuccess: async () => {
      onRenamed?.(final)
      await queryClient.invalidateQueries({ queryKey: ["recordings"] })
      onClose()
    },
  })
  return (
    <Dialog open onOpenChange={(next) => !next && !save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Rename recording</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (final === current) onClose()
            else if (!problem) save.mutate()
          }}
        >
          <Field data-invalid={save.isError} className="gap-1.5">
            <FieldLabel htmlFor="recording-rename">Name</FieldLabel>
            <Input
              id="recording-rename"
              autoFocus
              value={name}
              onChange={(event) => setName(event.target.value)}
              aria-invalid={save.isError || (final !== "" && Boolean(problem))}
              autoComplete="off"
              spellCheck={false}
            />
            {save.isError ? (
              <FieldError>
                <ErrorMessage error={save.error} message={recordingMessage(save.error)} />
              </FieldError>
            ) : (
              final !== "" && problem && <FieldError>{problem}</FieldError>
            )}
          </Field>
          <DialogFooter>
            <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={save.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={save.isPending || Boolean(problem)}>
              {save.isPending ? "Saving…" : "Save"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
