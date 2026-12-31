"use client"

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useEffect, useState } from "react"
import { passkeysQuery, useVaultPasskeys } from "@/lib/envvault/passkeys"
import { rotatePersonalKey, resetVault } from "@/lib/envvault/manage"
import { changePassword, newRecoveryCode, recoveryEnabled, replaceRecoveryCode } from "@/lib/envvault/protection"
import { EnvGate, useUnlocked, useVault } from "@/components/environment/env-gate"
import { EnvPasskeys } from "@/components/environment/env-passkeys"
import { PasswordForm, RecoveryCodeStep } from "@/components/environment/env-recovery-code"
import { ConfirmAction } from "@/components/list-toolbar"
import { Section, SettingRow } from "@/components/section"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/alert-dialog"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { Dialog, DialogContent, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { ErrorMessage } from "@/components/error-reference"
import { Skeleton } from "@/components/ui/skeleton"
import { useShellState } from "@/lib/use-shell-state"

type Change = "password" | "create" | "replace" | "off" | "key" | "reset"

/**
 * The password and the recovery code. While locked it is the unlock card (which holds the recovery path) and the
 * last resort, a reset; before there is a password it is the setup.
 */
export function EnvPasswordSettings() {
  const unlocked = useUnlocked()
  const client = useQueryClient()
  const [change, setChange] = useShellState<Change>("environment/env-password-settings.tsx:change")
  const [settingUp, setSettingUp] = useState(false)
  const close = () => setChange(undefined)
  const done = () => {
    close()
    return client.invalidateQueries({ queryKey: ["env-vault-recovery"] })
  }
  return (
    <>
      {unlocked && !settingUp ? (
        <>
          <Unlocked onChange={setChange} />
          <EnvPasskeys />
        </>
      ) : (
        <Locked onSettingUp={setSettingUp} />
      )}
      {/* Here, not in Unlocked: a change that fails locks the variables, and its dialog must stay to say why. */}
      {change === "key" && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && close()}
          title="Replace your encryption key?"
          description="Every variable of yours is encrypted again with a new key. This can take a moment."
          action="Replace key"
          pending="Replacing…"
          confirmName="ROTATE ENV"
          mutation={{
            mutationFn: rotatePersonalKey,
            onSuccess: () => client.invalidateQueries({ queryKey: ["env-names"] }),
          }}
        />
      )}
      {change === "reset" && <ResetDialog onClose={close} />}
      {change === "password" && <PasswordDialog onClose={close} onDone={done} />}
      {(change === "create" || change === "replace") && (
        <CodeDialog replacing={change === "replace"} onClose={close} onDone={done} />
      )}
      <TurnOff open={change === "off"} onClose={close} onDone={done} />
    </>
  )
}

function Locked({ onSettingUp }: { onSettingUp: (on: boolean) => void }) {
  const vault = useVault()
  const [resetting, setResetting] = useShellState("environment/env-password-settings.tsx:resetting", false)
  return (
    <>
      <EnvGate onSettingUp={onSettingUp}>{null}</EnvGate>
      {/* Most accounts have a password, so it holds its place while that is read, or could not be. */}
      {vault.data !== null && (
        <Section title="Password">
          <SettingRow
            label="Lost the password and the recovery code?"
            description="Starting over deletes your variables and your team keys."
          >
            <DangerButton disabled={!vault.data} onClick={() => setResetting(true)}>
              Start over
            </DangerButton>
          </SettingRow>
        </Section>
      )}
      {vault.data && <EnvPasskeys locked />}
      {resetting && <ResetDialog onClose={() => setResetting(false)} />}
    </>
  )
}

function Unlocked({ onChange }: { onChange: (change: Change) => void }) {
  const passkeys = useVaultPasskeys()
  const recovery = useQuery({ queryKey: ["env-vault-recovery"], queryFn: recoveryEnabled, staleTime: 0, gcTime: 0 })
  return (
    <Section title="Password">
      <SettingRow label="Environment password">
        <Button variant="outline" onClick={() => onChange("password")}>
          Change
        </Button>
      </SettingRow>
      <SettingRow
        label="Recovery code"
        description={
          recovery.isPending ? (
            <Skeleton className="my-0.5 h-4 w-8" />
          ) : recovery.isError ? (
            "Couldn’t be read"
          ) : recovery.data ? (
            "On"
          ) : passkeys.known ? (
            "Off"
          ) : (
            "Off. If you forget your password, your variables can’t be unlocked."
          )
        }
      >
        <span className="flex gap-2">
          {recovery.isPending ? (
            <Skeleton className="h-8 w-36" /> // whether there is one to replace is not known yet
          ) : recovery.isError ? (
            <Button variant="outline" onClick={() => void recovery.refetch()}>
              Retry
            </Button>
          ) : recovery.data ? (
            <>
              <Button variant="outline" onClick={() => onChange("replace")}>
                Replace
              </Button>
              <Button variant="outline" onClick={() => onChange("off")}>
                Turn off
              </Button>
            </>
          ) : (
            <Button variant="outline" onClick={() => onChange("create")}>
              Create
            </Button>
          )}
        </span>
      </SettingRow>
      <SettingRow
        label="Encryption key"
        description="Encrypts your variables again with a new key. Your password stays."
      >
        <Button variant="outline" onClick={() => onChange("key")}>
          Replace
        </Button>
      </SettingRow>
      <SettingRow
        label="Start over"
        description="Deletes your variables and your team keys, then asks for a new password."
      >
        <DangerButton onClick={() => onChange("reset")}>Start over</DangerButton>
      </SettingRow>
    </Section>
  )
}

function PasswordDialog({ onClose, onDone }: { onClose: () => void; onDone: () => unknown }) {
  const change = useMutation({ mutationFn: changePassword, onSuccess: onDone })
  return (
    <Dialog open onOpenChange={(open) => !open && !change.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>Change password</DialogTitle>
        <PasswordForm
          submitLabel="Change password"
          pendingLabel="Changing password…"
          pending={change.isPending}
          error={change.error}
          onSubmit={(p) => change.mutate(p)}
          onCancel={onClose}
        />
      </DialogContent>
    </Dialog>
  )
}

function CodeDialog({
  replacing,
  onClose,
  onDone,
}: {
  replacing: boolean
  onClose: () => void
  onDone: () => unknown
}) {
  const [code, setCode] = useState<string>()
  const save = useMutation({ mutationFn: () => replaceRecoveryCode(code!), onSuccess: onDone })
  const make = useMutation({ mutationFn: newRecoveryCode, onSuccess: setCode })
  useEffect(() => make.mutate(), []) // eslint-disable-line react-hooks/exhaustive-deps -- one new code per opening
  return (
    // Once the code is shown, only its own buttons close it.
    <Dialog open onOpenChange={(open) => !open && !code && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md" showCloseButton={!code}>
        <DialogTitle>{replacing ? "Replace recovery code" : "Create recovery code"}</DialogTitle>
        {code ? (
          <RecoveryCodeStep
            code={code}
            note={replacing ? "The old code no longer works." : undefined}
            confirmLabel={replacing ? "Replace" : "Create"}
            pending={save.isPending}
            error={save.error}
            onConfirm={() => save.mutate()}
            onCancel={onClose}
          />
        ) : (
          make.error && (
            <p className="text-sm text-destructive">
              <ErrorMessage error={make.error} />
            </p>
          )
        )}
      </DialogContent>
    </Dialog>
  )
}

function TurnOff({ open, onClose, onDone }: { open: boolean; onClose: () => void; onDone: () => unknown }) {
  const passkeys = useVaultPasskeys(open)
  const off = useMutation({ mutationFn: () => replaceRecoveryCode(""), onSuccess: onDone })
  return (
    <AlertDialog
      open={open}
      onOpenChange={(next) => {
        if (next || off.isPending) return
        off.reset()
        onClose()
      }}
    >
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Turn off the recovery code?</AlertDialogTitle>
          <AlertDialogDescription>
            {passkeys.known
              ? "Only your password and passkeys will unlock your variables. If you lose them all, they can’t be recovered."
              : "Only your password will unlock your variables. If you forget it, they can’t be recovered."}
          </AlertDialogDescription>
        </AlertDialogHeader>
        {off.isError && (
          <p className="text-sm text-destructive">
            <ErrorMessage error={off.error} />
          </p>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={off.isPending}>Cancel</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            disabled={off.isPending}
            onClick={(event) => {
              event.preventDefault()
              off.mutate()
            }}
          >
            {off.isPending ? "Turning off…" : "Turn off"}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

/** A new password when the old one is lost: every personal variable and team key goes. */
function ResetDialog({ onClose }: { onClose: () => void }) {
  const client = useQueryClient()
  const passkeys = useVaultPasskeys()
  const [typed, setTyped] = useShellState("environment/env-password-settings.tsx:typed", "")
  const reset = useMutation({
    mutationFn: resetVault,
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: passkeysQuery.queryKey }) // a new vault has none
      await client.invalidateQueries({ queryKey: ["env-names"] })
      await client.invalidateQueries({ queryKey: ["env-vault"] })
      await client.invalidateQueries({ queryKey: ["env-team"] })
      onClose()
    },
  })
  return (
    <Dialog open onOpenChange={(open) => !open && !reset.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>Start over</DialogTitle>
        <p className="text-sm text-muted-foreground">
          {passkeys.known
            ? "Your variables, team keys and passkeys are deleted."
            : "Your variables and team keys are deleted."}{" "}
          This can’t be undone.
        </p>
        <PasswordForm
          submitLabel="Delete and start over"
          pendingLabel="Deleting…"
          pending={reset.isPending}
          error={reset.error}
          ready={typed.trim() === "RESET ENV"}
          onSubmit={(password) => reset.mutate(password)}
          onCancel={onClose}
        >
          <Field className="gap-1.5">
            <FieldLabel htmlFor="reset-confirm" className="font-normal text-muted-foreground">
              Type <span className="font-mono font-medium text-foreground">RESET ENV</span> to confirm
            </FieldLabel>
            <Input
              id="reset-confirm"
              value={typed}
              autoComplete="off"
              onChange={(event) => setTyped(event.target.value)}
            />
          </Field>
        </PasswordForm>
      </DialogContent>
    </Dialog>
  )
}
