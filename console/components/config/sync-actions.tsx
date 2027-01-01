"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import {
  acceptConfigConsent,
  approveConfigRevision,
  forceConfig,
  forceWords,
  removeConfigConsent,
  type ConfigEnvironment,
  type ForceAction,
} from "@/lib/config-sync"
import { StartSync, useOwnMachine } from "@/components/config/start-sync"
import { SyncTerms } from "@/components/config/sync-terms"
import { machineOwner, meQuery, useApiQuery, type Machine } from "@/lib/api"
import { ConfirmAction } from "@/components/list-toolbar"
import { Section, SettingRow } from "@/components/section"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { ErrorMessage } from "@/components/error-reference"

/** Whether this page has the Approve button for the machine's waiting changes. */
export const canApprove = (environment: ConfigEnvironment) =>
  environment.assignment_version !== undefined &&
  Boolean(environment.repository_name && environment.remote_revision && environment.review?.length)

/** Whether Pull and Push are offered. */
export const canForce = (environment: ConfigEnvironment) =>
  environment.assignment_version !== undefined &&
  Boolean(environment.repository_name && environment.remote_revision) &&
  environment.consent_state !== "pending"

/** What can be done to a machine's sync from here; conflicts themselves are resolved in Git, on the machine. */
export function SyncActions({
  environment,
  machine,
  policyStarted = false,
  rulePending = false,
}: {
  environment: ConfigEnvironment
  machine?: Machine
  policyStarted?: boolean
  rulePending?: boolean
}) {
  const queryClient = useQueryClient()
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["config-sync"] })
  const [dialog, setDialog] = useState<"terms" | "remove" | ForceAction | null>(null)
  const [changing, setChanging] = useState(false)
  const mine = useOwnMachine(machine)
  const me = useApiQuery(meQuery).data
  const teamOwned = Boolean(machine && machineOwner(machine, me) === "team")
  const hideTeamControls = teamOwned && (policyStarted || (environment.source === "team" && rulePending))
  const fenced = environment.assignment_version !== undefined && environment.repository_name
  const approve = useMutation({ mutationFn: () => approveConfigRevision(environment), onSuccess: refresh })
  if (!fenced) return null
  const pending = environment.consent_state === "pending"
  const waiting = canApprove(environment)
  const force = canForce(environment)
  const mode = environment.mode
  const showPull = force && mode !== "push_only"
  const showPush = force && mode !== "pull_only"
  const showChange = Boolean(machine && mine && !hideTeamControls)
  const showStop = !pending && !hideTeamControls
  if (!pending && !waiting && !showPull && !showPush && !showChange && !showStop && !approve.isError) return null
  return (
    <Section title="Manage">
      {pending && (
        <SettingRow
          label="Syncing is waiting for you"
          description="Read what syncing keeps in the repository, then accept."
        >
          <Button onClick={() => setDialog("terms")}>Review and accept</Button>
        </SettingRow>
      )}
      {waiting && (
        <SettingRow label="Approve repository changes" description="The machine applies them once you approve.">
          <Button disabled={approve.isPending} onClick={() => approve.mutate()}>
            {approve.isPending ? "Approving…" : "Approve"}
          </Button>
        </SettingRow>
      )}
      {approve.isError && (
        <p className="border-b border-divider py-2 text-sm text-destructive">
          <ErrorMessage error={approve.error} />
        </p>
      )}
      {showPull && (
        <SettingRow label="Pull from repository" description="Replace this machine’s files with the repository’s.">
          <Button variant="outline" onClick={() => setDialog("force_pull")}>
            Pull
          </Button>
        </SettingRow>
      )}
      {showPush && (
        <SettingRow label="Push to repository" description="Replace the repository’s files with this machine’s.">
          <Button variant="outline" onClick={() => setDialog("force_push")}>
            Push
          </Button>
        </SettingRow>
      )}
      {machine && showChange && !changing && (
        <SettingRow label="Repository and direction" description="Sync another repository, or the other way.">
          <Button variant="outline" onClick={() => setChanging(true)}>
            Change
          </Button>
        </SettingRow>
      )}
      {machine && showChange && changing && (
        <div className="border-b border-divider pb-4">
          <StartSync machine={machine} environment={environment} onDone={() => setChanging(false)} />
        </div>
      )}
      {showStop && (
        <SettingRow label="Stop syncing" description="The machine stops syncing at once.">
          <DangerButton onClick={() => setDialog("remove")}>Stop syncing</DangerButton>
        </SettingRow>
      )}
      {dialog === "terms" && (
        <SyncTerms
          machineId={environment.machine_id}
          alias={environment.alias}
          action="Accept"
          pending="Accepting…"
          accept={(warningRevision) => acceptConfigConsent(environment, warningRevision)}
          onClose={() => setDialog(null)}
          onDone={refresh}
        />
      )}
      {(dialog === "force_pull" || dialog === "force_push") && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setDialog(null)}
          title={
            dialog === "force_pull" ? `Pull over ${environment.alias}’s files?` : "Push over the repository’s files?"
          }
          description={
            dialog === "force_pull"
              ? "The repository’s version replaces the files here, conflicts included. Replaced versions stay in Git history."
              : "This machine’s version replaces the repository’s files, conflicts included. Replaced versions stay in Git history."
          }
          action={dialog === "force_pull" ? "Pull" : "Push"}
          pending="Queuing…"
          confirmName={forceWords[dialog]}
          mutation={{ mutationFn: () => forceConfig(environment, dialog), onSuccess: refresh }}
        />
      )}
      {dialog === "remove" && showStop && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setDialog(null)}
          title={`Stop syncing ${environment.alias}?`}
          description={
            policyStarted
              ? "It stops syncing now. Files already on it stay."
              : "It stops syncing now. To start again, review and accept the terms."
          }
          action="Stop syncing"
          pending="Stopping…"
          mutation={{ mutationFn: () => removeConfigConsent(environment), onSuccess: refresh }}
        />
      )}
    </Section>
  )
}
