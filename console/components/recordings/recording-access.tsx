"use client"

import { ArrowsClockwiseIcon, DotsThreeVerticalIcon, KeyIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState, useSyncExternalStore } from "react"
import { useApiQuery, workspacesQuery } from "@/lib/api"
import { subscribeVaultLock, vaultUnlocked } from "@/lib/envvault/crypto"
import {
  grantRecordingKey,
  keyHeld,
  recordingKeyQuery,
  recordingMessage,
  resetRecordingKey,
  rotateRecordingKey,
  waitingViewers,
} from "@/lib/recordings"
import { EnvUnlock } from "@/components/environment/env-unlock"
import { ConfirmAction } from "@/components/list-toolbar"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { ErrorMessage } from "@/components/error-reference"

/**
 * Viewers added after the key was made have no copy of it until someone holding one seals it for them, in their
 * browser. A holder sees this until nobody is waiting.
 */
export function RecordingAccess({ teamId }: { teamId: string }) {
  const queryClient = useQueryClient()
  const key = useApiQuery({ ...recordingKeyQuery(teamId), enabled: Boolean(teamId) }).data
  const unlocked = useSyncExternalStore(subscribeVaultLock, vaultUnlocked, () => false)
  const [asked, setAsked] = useState(false)
  const grant = useMutation({
    mutationFn: () => grantRecordingKey(teamId, key!),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: recordingKeyQuery(teamId).queryKey }),
  })
  const waiting = key ? waitingViewers(key).length : 0
  if (!key?.key || !key.my_key || waiting === 0) return null
  return (
    <div className="flex flex-col gap-3" data-recording-access>
      <div className="flex flex-wrap items-center gap-3 surface rounded-lg p-4 text-sm">
        <KeyIcon className="size-4 shrink-0 text-muted-foreground" />
        <span className="min-w-0 flex-1">
          {waiting === 1 ? "One person can replay but can’t" : `${waiting} people can replay but can’t`} open recordings
          yet.
        </span>
        <Button
          size="lg"
          disabled={grant.isPending}
          onClick={() => (unlocked ? grant.mutate() : setAsked(true))}
        >
          {grant.isPending ? "Giving access…" : "Give access"}
        </Button>
        {grant.isError && <p className="w-full text-destructive">{<ErrorMessage error={grant.error} message={recordingMessage(grant.error)} />}</p>}
      </div>
      {asked && !unlocked && <EnvUnlock title="Enter your environment password to give them access." />}
    </div>
  )
}

/**
 * What the recording list shows about a team's key, only when it needs a person: copies to give, a key nobody holds any
 * more (the owner resets it), and "Replace key" in a menu for the toolbar. Personal recordings have none of the latter two.
 */
export function useRecordingKeyActions(teamId: string): { notices: React.ReactNode; menu: React.ReactNode } {
  const queryClient = useQueryClient()
  // Your role in the team that owns these recordings, which need not be the selected one (a shared machine).
  const role = useApiQuery(workspacesQuery).data?.find((item) => item.kind === "team" && item.id === teamId)?.role
  const state = useApiQuery({ ...recordingKeyQuery(teamId), enabled: Boolean(teamId) }).data
  const [replacing, setReplacing] = useState(false)
  const [resetting, setResetting] = useState(false)
  const unlocked = useSyncExternalStore(subscribeVaultLock, vaultUnlocked, () => false)
  const [asked, setAsked] = useState(false)
  const admin = role === "owner" || role === "admin"
  // Replacing needs this person's own copy of the current key: it signs the new one.
  const replaceable = admin && state?.key && state.my_key?.generation === state.key.generation
  // Resetting is for a key nobody holds any more, and only the team owner's ENV key can sign it.
  const resettable = role === "owner" && state?.key?.reset_public_key && !keyHeld(state)
  const refresh = () => queryClient.invalidateQueries({ queryKey: recordingKeyQuery(teamId).queryKey })
  const notices = (
    <>
      <RecordingAccess teamId={teamId} />
      {resettable && (
        <div className="flex flex-wrap items-center gap-3 surface rounded-lg p-4 text-sm" data-recording-key-lost>
          <KeyIcon className="size-4 shrink-0 text-muted-foreground" />
          <span className="min-w-0 flex-1">Nobody has the recording key any more.</span>
          <Button size="lg" onClick={() => (unlocked ? setResetting(true) : setAsked(true))} data-recording-key-reset>
            Reset key
          </Button>
        </div>
      )}
      {asked && !unlocked && <EnvUnlock title="Enter your environment password to change the recording key." />}
      {replacing && state && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setReplacing(false)}
          title="Replace the recording key?"
          description="New recordings use a new key. Everyone who can replay keeps access, and older recordings stay readable."
          action="Replace key"
          pending="Replacing…"
          confirmName={teamId}
          mutation={{ mutationFn: () => rotateRecordingKey(teamId, state), onSuccess: refresh }}
        />
      )}
      {resetting && state && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setResetting(false)}
          title="Reset the recording key?"
          description="Nobody has the current recording key any more, so it can’t be replaced. This makes a new one. Recordings made before can never be opened again, by anyone, including you. Everyone who can replay gets the new key."
          action="Reset key, discard old recordings"
          pending="Resetting…"
          confirmName={teamId}
          mutation={{ mutationFn: () => resetRecordingKey(teamId, state), onSuccess: refresh }}
        />
      )}
    </>
  )
  const menu = replaceable ? (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="ghost" size="icon-lg" aria-label="Recording key actions" />}>
        <DotsThreeVerticalIcon weight="bold" className="size-4" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-56">
        <DropdownMenuItem
          onClick={() => (unlocked ? setReplacing(true) : setAsked(true))}
          data-recording-key-replace
        >
          <ArrowsClockwiseIcon /> Replace key
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  ) : null
  return { notices, menu }
}
