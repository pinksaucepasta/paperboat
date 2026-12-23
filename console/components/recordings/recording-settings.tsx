"use client"

import { TrashIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState, useSyncExternalStore } from "react"
import { ApiError, useApiQuery } from "@/lib/api"
import { subscribeVaultLock, vaultUnlocked } from "@/lib/envvault/crypto"
import { toast } from "sonner"
import { parsePolicy, personName, policyHidden, policyQuery, savePolicy, validatePolicy, type Policy } from "@/lib/policy"
import {
  editRecordingRules,
  ensureRecordingKey,
  putManualStart,
  recordingKeyQuery,
  recordingLoadError,
  recordingMessage,
  recordingRules,
  recordsSessions,
  keyHeld,
  resetRecordingKey,
  rotateRecordingKey,
  subjectLabel,
  type RecordingAction,
  type RecordingKeyState,
  type RecordingViewer,
} from "@/lib/recordings"
import type { Team } from "@/lib/teams"
import { ChangesDialog } from "@/components/access/changes-dialog"
import { NativeSelect } from "@/components/native-select"
import { EnvUnlock } from "@/components/environment/env-unlock"
import { ConfirmAction } from "@/components/list-toolbar"
import { RecordingAccess } from "@/components/recordings/recording-access"
import { Row, Section, SettingRow } from "@/components/section"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/**
 * Team → Recordings: the team recording key, who may start recordings by hand, and the policy rules that record
 * sessions or allow replay. Owners and admins change them; auditors see them.
 */
export function RecordingSettings({
  team,
  names,
  admin,
  owner,
}: {
  team: Team
  names: Map<string, string>
  admin: boolean
  owner: boolean
}) {
  const key = useApiQuery(recordingKeyQuery(team.team_id))
  const policy = useApiQuery(policyQuery(team.team_id))
  if (key.error instanceof ApiError && key.error.code === "team_plan_required")
    return (
      <p className="rounded-lg bg-surface px-4 py-3 text-sm text-muted-foreground" data-recordings-upgrade>
        This team needs the Teams plan to record.{" "}
        <Link href="/billing" className="text-foreground underline underline-offset-4">
          Upgrade
        </Link>
      </p>
    )
  if (key.isError) return <LoadError what="recording settings" error={recordingLoadError(key.error)} retry={() => key.refetch()} />
  return (
    <div className="flex flex-col gap-10" data-recording-settings>
      <RecordingAccess teamId={team.team_id} />
      <KeySection teamId={team.team_id} state={key.data} names={names} admin={admin} owner={owner} />
      <ManualStartSection teamId={team.team_id} state={key.data} admin={admin} />
      {!policyHidden(policy.error) && <SharingSection policy={policy.data} />}
      {!policyHidden(policy.error) && <RulesSection policy={policy.data} admin={admin} />}
    </div>
  )
}

const viewerStatus = (viewer: RecordingViewer, hasKey: boolean) =>
  !viewer.sharing_public_key
    ? "No environment password yet"
    : !hasKey
      ? "Gets a copy at setup"
      : viewer.has_grant
        ? "Can replay"
        : "Waiting for a copy"

function KeySection({
  teamId,
  state,
  names,
  admin,
  owner,
}: {
  teamId: string
  state: RecordingKeyState | undefined
  names: Map<string, string>
  admin: boolean
  owner: boolean
}) {
  const queryClient = useQueryClient()
  const sealable = (state?.viewers ?? []).filter((viewer): viewer is Required<RecordingViewer> =>
    Boolean(viewer.sharing_public_key),
  )
  const [replacing, setReplacing] = useState(false)
  const [resetting, setResetting] = useState(false)
  const unlocked = useSyncExternalStore(subscribeVaultLock, vaultUnlocked, () => false)
  const [asked, setAsked] = useState(false)
  // Replacing needs this person's own copy of the current key: it signs the new one.
  const replaceable = admin && state?.key && state.my_key?.generation === state.key.generation
  // Resetting is for a key nobody holds any more, and only the team owner's ENV key can sign it.
  const resettable = owner && state?.key?.reset_public_key && !keyHeld(state)
  const reset = resettable && (
    <Button
      variant="outline"
      size="lg"
      onClick={() => (unlocked ? setResetting(true) : setAsked(true))}
      data-recording-key-reset
    >
      Reset key
    </Button>
  )
  const replace = replaceable && (
    <Button
      variant="outline"
      size="lg"
      onClick={() => (unlocked ? setReplacing(true) : setAsked(true))}
      data-recording-key-replace
    >
      Replace key
    </Button>
  )
  return (
    <Section title="Recording key" action={replace || reset || undefined}>
      <Row label="Status">
        {!state ? (
          <Skeleton className="my-0.5 h-4 w-24" />
        ) : state.key ? (
          <span data-recording-key="ready" data-generation={state.key.generation}>
            Ready
          </span>
        ) : (
          <span data-recording-key="missing">Created on the first recording</span>
        )}
      </Row>
      {state && !state.key && sealable.length === 0 && (
        <p className="border-b border-divider py-3 text-sm text-muted-foreground">
          Add a replay rule first.
        </p>
      )}
      {asked && !unlocked && (
        <EnvUnlock title="Enter your environment password to change the recording key." />
      )}
      {replacing && state && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setReplacing(false)}
          title="Replace the recording key?"
          description="New recordings use a new key. Everyone who can replay keeps access, and older recordings stay readable."
          action="Replace key"
          pending="Replacing…"
          confirmName={teamId}
          mutation={{
            mutationFn: () => rotateRecordingKey(teamId, state),
            onSuccess: () => queryClient.invalidateQueries({ queryKey: recordingKeyQuery(teamId).queryKey }),
          }}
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
          mutation={{
            mutationFn: () => resetRecordingKey(teamId, state),
            onSuccess: () => queryClient.invalidateQueries({ queryKey: recordingKeyQuery(teamId).queryKey }),
          }}
        />
      )}
      {state?.viewers.map((viewer) => (
        <Row key={viewer.account_id} label={names.get(viewer.account_id) ?? viewer.account_id}>
          <span className="text-muted-foreground">{viewerStatus(viewer, Boolean(state.key))}</span>
        </Row>
      ))}
    </Section>
  )
}

function ManualStartSection({
  teamId,
  state,
  admin,
}: {
  teamId: string
  state: RecordingKeyState | undefined
  admin: boolean
}) {
  const queryClient = useQueryClient()
  const change = useMutation({
    mutationFn: (adminsOnly: boolean) => putManualStart(teamId, adminsOnly ? "admins" : "anyone"),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: recordingKeyQuery(teamId).queryKey }),
  })
  const adminsOnly = (change.isPending ? change.variables : state?.manual_start === "admins") ?? false
  return (
    <Section title="Starting by hand">
      <SettingRow
        label="Only admins start recordings"
        description="Otherwise anyone in a terminal can start recording it."
        htmlFor="recording-admins-only"
      >
        <Switch
          id="recording-admins-only"
          checked={adminsOnly}
          disabled={!admin || !state || change.isPending}
          onCheckedChange={(checked) => change.mutate(checked)}
        />
      </SettingRow>
      {change.isError && (
        <p className="py-3 text-sm text-destructive">
          {<ErrorMessage error={change.error} message={recordingMessage(change.error)} />}
        </p>
      )}
    </Section>
  )
}

/** Who recordings may be shared with is a line of the policy file, whose editors change it there. */
function SharingSection({ policy }: { policy: Policy | undefined }) {
  const allowed = policy && (parsePolicy(policy.policy)?.recording_sharing ?? "anyone")
  return (
    <Section
      title="Sharing by link"
      action={
        policy?.can_edit === "all" && (
          <Button size="lg" variant="outline" nativeButton={false} render={<Link href="/access" />}>
            Change in policy
          </Button>
        )
      }
    >
      <Row label="Recordings can be opened by">
        {allowed ? (
          <span data-recording-sharing={allowed}>
            {{ anyone: "Anyone with the link", emails: "People you choose, by email", off: "Nobody outside the team" }[allowed]}
          </span>
        ) : (
          <Skeleton className="my-0.5 h-4 w-32" />
        )}
      </Row>
    </Section>
  )
}

const actionTitles: Record<RecordingAction, string> = { record: "Recorded", recording_view: "Can replay" }

function RulesSection({ policy, admin }: { policy: Policy | undefined; admin: boolean }) {
  const queryClient = useQueryClient()
  const [adding, setAdding] = useShellState("recordings/recording-settings.tsx:adding", false)
  const [saving, setSaving] = useState<{ title: string; text: string } | null>(null)
  const rules = policy ? recordingRules(policy.policy) : []
  const editable = admin && policy?.can_edit === "all"
  // Rewriting a file with comments would drop them; such files are edited on Access.
  const rewritable = policy
    ? editRecordingRules(policy.policy, { add: { action: "record", src: "*", dst: "machine:*" } }) !== undefined
    : false
  return (
    <Section
      title="Rules"
      info={{
        title: "Rules",
        body: "Terminals of the people a rule names are recorded on its machines. SSH and pb exec aren’t covered by rules; pb exec records with --record.",
      }}
      action={
        editable && rewritable ? (
          <Button size="lg" variant="outline" onClick={() => setAdding(true)}>
            Add rule
          </Button>
        ) : undefined
      }
    >
      {!policy ? (
        <Row label="Recorded">
          <Skeleton className="my-0.5 h-4 w-40" />
        </Row>
      ) : rules.length === 0 ? (
        <p className="border-b border-divider py-3 text-sm text-muted-foreground">No recording or replay rules.</p>
      ) : (
        rules.map((rule) => (
          <div
            key={`${rule.index}-${rule.action}`}
            className="flex min-h-12 items-center gap-4 border-b border-divider py-2 text-sm"
            data-recording-rule={rule.action}
          >
            <span className="w-24 shrink-0 text-muted-foreground">{actionTitles[rule.action]}</span>
            <span className="min-w-0 flex-1 wrap-break-word">
              {rule.src.map((entry) => subjectLabel(entry, policy.names)).join(", ")} <span className="text-muted-foreground">on</span>{" "}
              {rule.dst.map((entry) => subjectLabel(entry, policy.names)).join(", ")}
            </span>
            {editable && rewritable && (
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label="Remove rule"
                onClick={() =>
                  setSaving({ title: "Remove rule", text: editRecordingRules(policy.policy, { remove: rule })! })
                }
              >
                <TrashIcon />
              </Button>
            )}
          </div>
        ))
      )}
      {editable && policy && !rewritable && (
        <p className="py-3 text-sm text-muted-foreground">
          The policy file has comments. Change recording rules in the{" "}
          <Link href="/access" className="text-foreground underline underline-offset-4">
            policy file
          </Link>
          .
        </p>
      )}
      {adding && policy && (
        <AddRuleDialog
          policy={policy}
          onClose={() => setAdding(false)}
          onReady={(text) => {
            setAdding(false)
            setSaving({ title: "Add rule", text })
          }}
        />
      )}
      {saving && policy && (
        <ChangesDialog
          names={policy.names}
          workspace={policy.workspace}
          title={saving.title}
          verb="Save"
          review={(signal) => validatePolicy(policy.workspace, saving.text, signal)}
          run={(fields) =>
            savePolicy(policy.workspace, { policy: saving.text, expected_version: policy.version, ...fields })
          }
          onClose={() => setSaving(null)}
          onDone={() => {
            setSaving(null)
            // A record rule records from now on, so it needs the key: the first one makes generation 1 (no-op after).
            const recording = recordsSessions(saving.text)
            void (recording ? ensureRecordingKey(policy.workspace) : Promise.resolve(false))
              .catch((error: unknown) => toast.error(recordingMessage(error)))
              // A replay rule adds or removes viewers, which the key section seals for.
              .finally(() => queryClient.invalidateQueries({ queryKey: recordingKeyQuery(policy.workspace).queryKey }))
          }}
        />
      )}
    </Section>
  )
}

type Who = "*" | "role:admin" | "group" | "user"
type Where = "machine:*" | "tag" | "machine"

/** Who and where for one rule; the policy check that follows lists who gains what before it saves. */
function AddRuleDialog({
  policy,
  onClose,
  onReady,
}: {
  policy: Policy
  onClose: () => void
  onReady: (text: string) => void
}) {
  const [action, setAction] = useShellState<RecordingAction>("recordings/recording-settings.tsx:action", "record")
  const [who, setWho] = useShellState<Who>("recordings/recording-settings.tsx:who", "*")
  const [whoName, setWhoName] = useShellState("recordings/recording-settings.tsx:whoName", "")
  const [where, setWhere] = useShellState<Where>("recordings/recording-settings.tsx:where", "tag")
  const [whereName, setWhereName] = useShellState("recordings/recording-settings.tsx:whereName", "")
  const src =
    who === "group" || who === "user" ? (whoName ? `${who}:${whoName.replace(/^(group|user):/, "")}` : "") : who
  const dst =
    where === "tag" || where === "machine"
      ? whereName
        ? `${where}:${whereName.replace(/^(tag|machine):/, "")}`
        : ""
      : where
  const options = (list: string[], prefix: string) => list.map((name) => name.replace(prefix, ""))
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Add rule</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            const text = src && dst ? editRecordingRules(policy.policy, { add: { action, src, dst } }) : undefined
            if (text) onReady(text)
          }}
        >
          <ToggleGroup
            value={[action]}
            onValueChange={(next) => next[0] && setAction(next[0] as RecordingAction)}
            variant="segmented"
          >
            <ToggleGroupItem value="record">Record sessions</ToggleGroupItem>
            <ToggleGroupItem value="recording_view">Allow replay</ToggleGroupItem>
          </ToggleGroup>
          <div className="flex flex-col gap-4 border-t border-divider pt-4">
            <Field className="gap-1.5">
              <FieldLabel>Who</FieldLabel>
              <ToggleGroup
                value={[who]}
                onValueChange={(next) => {
                  if (!next[0]) return
                  setWho(next[0] as Who)
                  setWhoName("")
                }}
                variant="segmented"
              >
                <ToggleGroupItem value="*">Everyone</ToggleGroupItem>
                <ToggleGroupItem value="role:admin">Admins</ToggleGroupItem>
                <ToggleGroupItem value="group">Group</ToggleGroupItem>
                <ToggleGroupItem value="user">Member</ToggleGroupItem>
              </ToggleGroup>
              {who === "group" && (
                <NameInput
                  label="Group"
                  value={whoName}
                  onChange={setWhoName}
                  options={options(policy.names.groups, "group:")}
                />
              )}
              {who === "user" && (
                <NativeSelect aria-label="Member" value={whoName} onChange={(event) => setWhoName(event.target.value)}>
                  <option value="">Choose a member</option>
                  {options(policy.names.users, "user:").map((email) => (
                    <option key={email} value={email}>
                      {personName(policy.names, email)}
                    </option>
                  ))}
                </NativeSelect>
              )}
            </Field>
            <Field className="gap-1.5">
              <FieldLabel>On</FieldLabel>
              <ToggleGroup
                value={[where]}
                onValueChange={(next) => next[0] && setWhere(next[0] as Where)}
                variant="segmented"
              >
                <ToggleGroupItem value="tag">Tagged</ToggleGroupItem>
                <ToggleGroupItem value="machine">One machine</ToggleGroupItem>
                <ToggleGroupItem value="machine:*">All machines</ToggleGroupItem>
              </ToggleGroup>
              {(where === "tag" || where === "machine") && (
                <NameInput
                  label={where === "tag" ? "Tag" : "Machine"}
                  value={whereName}
                  onChange={setWhereName}
                  options={
                    where === "tag" ? options(policy.names.tags, "tag:") : options(policy.names.machines, "machine:")
                  }
                />
              )}
            </Field>
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" size="lg" onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!src || !dst}>
              Review
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function NameInput({
  label,
  value,
  onChange,
  options,
}: {
  label: string
  value: string
  onChange: (value: string) => void
  options: string[]
}) {
  const list = `recording-${label.toLowerCase()}-names`
  return (
    <>
      <Input
        aria-label={label}
        placeholder={label}
        list={list}
        value={value}
        onChange={(event) => onChange(event.target.value.trim())}
        autoComplete="off"
        spellCheck={false}
      />
      <datalist id={list}>
        {options.map((name) => (
          <option key={name} value={name} />
        ))}
      </datalist>
    </>
  )
}
