"use client"

import { useQuery } from "@tanstack/react-query"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { CodeField, isCode } from "@/components/code-field"
import { TextField } from "@/components/fields"
import { NewPassword, passwordMin, passwordRule } from "@/components/new-password"
import { Panel } from "@/components/page"
import { SignInPasskeys, type PasskeyServer } from "@/components/passkey-list"
import { AuthenticatorCode } from "@/components/authenticator-code"
import type { DialogControl } from "@/components/row-menu"
import { SettingRow } from "@/components/section"
import { Button } from "@/components/button"
import { api, post, send, useApiQuery, useOperator, type Data } from "@/lib/api"
import { publicConfig } from "@/lib/runtime-config"

const codesOf = (result: { recovery_codes: string[] }) => [
  { label: "Recovery codes", value: result.recovery_codes.join("\n"), file: "paperboat-admin-recovery-codes.txt" },
]

function NameDialog({ present, ...control }: { present: string } & DialogControl) {
  const [name, setName] = useState(present)
  return (
    <ActionDialog
      {...control}
      title="Change your name"
      description="Your colleagues see it."
      target="me"
      submitLabel="Change name"
      pendingLabel="Changing name…"
      valid={name.trim() !== "" && name.trim() !== present}
      run={() => post("/v1/operator/name", { name })}
    >
      <TextField label="Name" autoComplete="name" value={name} onChange={setName} maxLength={80} />
    </ActionDialog>
  )
}

function PasswordDialog(control: DialogControl) {
  const [present, setPresent] = useState("")
  const [next, setNext] = useState("")
  const [code, setCode] = useState("")
  return (
    <ActionDialog
      {...control}
      title="Change your password"
      description="You are signed out everywhere else."
      target="me"
      submitLabel="Change password"
      pendingLabel="Changing password…"
      valid={present !== "" && next.length >= passwordMin && isCode(code)}
      run={() => post("/v1/operator/password", { password: present, new_password: next, code })}
    >
      {(error) => (
        <>
          <TextField
            label="Present password"
            type="password"
            autoComplete="current-password"
            value={present}
            onChange={setPresent}
          />
          <NewPassword label="New password" value={next} onChange={setNext} />
          <CodeField value={code} onChange={setCode} error={error} />
        </>
      )}
    </ActionDialog>
  )
}

function CodesDialog(control: DialogControl) {
  const [code, setCode] = useState("")
  return (
    <ActionDialog<{ recovery_codes: string[] }>
      {...control}
      title="Make new recovery codes"
      description="Your present codes stop working."
      target="me"
      submitLabel="Make new codes"
      pendingLabel="Making new codes…"
      valid={isCode(code)}
      run={() => post("/v1/operator/mfa/recovery-codes", { code })}
      secrets={codesOf}
    >
      {(error) => <CodeField autoFocus value={code} onChange={setCode} error={error} />}
    </ActionDialog>
  )
}

/** Two steps: prove the present app, then the new one. The present app works until the second is done. */
function AuthenticatorDialog(control: DialogControl) {
  const [enrollment, setEnrollment] = useState<{ secret: string; otpauth_uri: string }>()
  const [code, setCode] = useState("")
  if (!enrollment)
    return (
      <ActionDialog
        {...control}
        key="present"
        title="Replace your authenticator"
        description="The present one keeps working until the new one is set up."
        target="me"
        submitLabel="Continue"
        pendingLabel="Continuing…"
        keepOpen
        valid={isCode(code)}
        run={async () => {
          setEnrollment(await post("/v1/operator/mfa/replace", { code }))
          setCode("")
        }}
      >
        {(error) => (
          <CodeField label="6-digit code of the present one" autoFocus value={code} onChange={setCode} error={error} />
        )}
      </ActionDialog>
    )
  return (
    <ActionDialog<{ recovery_codes: string[] }>
      {...control}
      key="new"
      title="Set up the new authenticator"
      description="Scan this with the app, or type the key. You are signed out everywhere else and get new recovery codes."
      target="me"
      submitLabel="Replace"
      pendingLabel="Replacing…"
      valid={isCode(code)}
      run={() => post("/v1/operator/mfa/replace/confirm", { code })}
      secrets={codesOf}
    >
      {(error) => (
        <>
          <AuthenticatorCode secret={enrollment.secret} uri={enrollment.otpauth_uri} />
          <CodeField label="6-digit code of the new one" value={code} onChange={setCode} error={error} />
        </>
      )}
    </ActionDialog>
  )
}

const roles = { admin: "Admin", support: "Support", billing: "Billing", operations: "Operations" }

/** How the signed-in operator signs in; everyone has this tab. */
export function MySignIn() {
  const me = useOperator()
  const [open, setOpen] = useState<"name" | "password" | "authenticator" | "codes">()
  const control = { open: true, onOpenChange: () => setOpen(undefined) }
  return (
    <Panel title="My sign-in">
      <div className="border-t border-divider">
        <SettingRow label="Name" description={me && (me.name || "Not given yet")}>
          <Button variant="outline" size="lg" disabled={!me} onClick={() => setOpen("name")}>
            Change
          </Button>
        </SettingRow>
        <SettingRow
          label="Email"
          description={
            me && <span className="block truncate" title={me.email}>{`${me.email}, ${roles[me.role]}`}</span>
          }
        >
          {null}
        </SettingRow>
        <SettingRow label="Password" description={passwordRule}>
          <Button variant="outline" size="lg" onClick={() => setOpen("password")}>
            Change
          </Button>
        </SettingRow>
        <SettingRow label="Authenticator" description="Asked for after your password.">
          <Button variant="outline" size="lg" onClick={() => setOpen("authenticator")}>
            Replace
          </Button>
        </SettingRow>
        <SettingRow label="Recovery codes" description="Each opens the panel once when the authenticator is lost.">
          <Button variant="outline" size="lg" onClick={() => setOpen("codes")}>
            Make new codes
          </Button>
        </SettingRow>
      </div>
      {open === "name" && me && <NameDialog {...control} present={me.name} />}
      {open === "password" && <PasswordDialog {...control} />}
      {open === "authenticator" && <AuthenticatorDialog {...control} />}
      {open === "codes" && <CodesDialog {...control} />}
    </Panel>
  )
}

const passkeysPath = "/v1/operator/passkeys"
const passkeyPath = (id: string) => `${passkeysPath}/${encodeURIComponent(id)}`
const passkeyServer: PasskeyServer = {
  start: (proof) => post(`${passkeysPath}/start`, proof),
  add: (credential) => post(passkeysPath, { credential }),
  rename: (id, name) => send("PATCH", passkeyPath(id), { name }),
  remove: (id) => send("DELETE", passkeyPath(id)),
}

/** The operator's passkeys, each in place of the password and the authenticator. */
export function MyPasskeys() {
  const queryKey = ["my-passkeys"]
  const list = useApiQuery<Data<"/v1/operator/passkeys">>(queryKey, passkeysPath)
  const own = Boolean(publicConfig().selfHosted)
  // A self-hosted server's admins may have switched them off, with the passwords.
  const options = useQuery({
    queryKey: ["sign-in-options"],
    queryFn: () => api<Data<"/v1/auth/options">>("/v1/auth/options"),
    enabled: own,
  })
  return (
    <SignInPasskeys
      query={list}
      queryKey={queryKey}
      server={passkeyServer}
      proof={list.data && { password: list.data.needs_password, code: true }}
      on={options.data?.passkeys}
    />
  )
}
