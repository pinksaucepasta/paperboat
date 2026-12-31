"use client"

import { useCount } from "@/lib/last-count"
import { TextSkeleton } from "@/components/skeletons"
import { usePageParam } from "@/lib/use-page-param"
import { signInSessionRow } from "@/lib/session-rows"
import { StatusDot, WithDot } from "@/components/status-dot"
import { HoverTip } from "@/components/hover-tip"
import { SessionsList } from "@/components/sessions-list"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import {
  accountCall,
  passkeyServer,
  signInMethodsQuery,
  signInOptionsQuery,
  signInPasskeysQuery,
  signInSessionsPageSize,
  signInSessionsQuery,
  startProvider,
  type FactorSetup,
  type RecoveryCodes as Codes,
} from "@/lib/accounts"
import { useApiQuery } from "@/lib/api"
import { removePasskey, useVaultPasskeys } from "@/lib/envvault/passkeys"
import { errorToast, Failed } from "@/components/error-reference"
import { FormDialog } from "@/components/form-dialog"
import { TextField } from "@/components/fields"
import { NewPassword } from "@/components/new-password"
import { SignInPasskeys } from "@/components/passkey-list"
import { useProof, type SignInProof } from "@/components/proof-fields"
import { SecondFactorSetup, setupFactor } from "@/components/accounts/second-factor"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { RecoveryCodes } from "@/components/recovery-codes"
import { Section, SettingRow } from "@/components/section"
import { Button } from "@/components/button"
import { CodeField } from "@/components/code-field"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Skeleton } from "@/components/ui/skeleton"

type Provider = { id: string; name: string }
type Open = "password" | "setup" | "off" | "codes" | { disconnect: Provider } | { connect: Provider }

/** How you sign in to a server with its own accounts: password, second factor and connected providers. */
export function SignInMethodsSection() {
  const methods = useApiQuery(signInMethodsQuery)
  const options = useApiQuery(signInOptionsQuery)
  const queryClient = useQueryClient()
  const [open, setOpen] = useState<Open>()
  const close = () => {
    setOpen(undefined)
    void queryClient.invalidateQueries({ queryKey: signInMethodsQuery.queryKey })
  }
  const data = methods.data
  const connected = new Map(data?.providers.map((each) => [each.provider_id, each]))
  // Also those an admin has since switched off, so that they can still be disconnected.
  const providers = new Map(
    [...(options.data?.providers ?? []), ...(data?.providers ?? [])].map((each) => [each.provider_id, each.name]),
  )
  const factor = useCount("factor", data && Number(data.second_factor.on)) === 1
  const others = useCount("providers", data && options.data && providers.size)
  return (
    <Section title="Sign-in">
      {!data && methods.isError ? (
        <LoadError what="how you sign in" error={methods.error} retry={() => methods.refetch()} />
      ) : !data ? (
        <>
          {/* Password first, then the second factor, then what this account has. */}
          <SettingRow label="Password">
            <Skeleton className="h-8 w-16" />
          </SettingRow>
          <SettingRow label="Second factor" description={<TextSkeleton line="" className="w-8" />}>
            <Skeleton className="h-8 w-16" />
          </SettingRow>
          {factor && (
            <SettingRow label="Recovery codes" description={<TextSkeleton line="" className="w-20" />}>
              <Skeleton className="h-8 w-20" />
            </SettingRow>
          )}
          {Array.from({ length: others }, (_, index) => (
            <SettingRow
              key={index}
              label={<TextSkeleton className="w-24" />}
              description={<TextSkeleton line="" className="w-32" />}
            >
              <Skeleton className="h-8 w-20" />
            </SettingRow>
          ))}
        </>
      ) : (
        <>
          {(data.password || options.data?.password) && (
            <SettingRow label="Password">
              <Button variant="outline" onClick={() => setOpen("password")}>
                {data.password ? "Change" : "Set"}
              </Button>
            </SettingRow>
          )}
          <SettingRow label="Second factor" description={data.second_factor.on ? "On" : "Off"}>
            {data.second_factor.on ? (
              !data.second_factor.required && (
                <Button variant="outline" onClick={() => setOpen("off")}>
                  Turn off
                </Button>
              )
            ) : (
              <Button variant="outline" onClick={() => setOpen("setup")}>
                Set up
              </Button>
            )}
          </SettingRow>
          {data.second_factor.on && (
            <SettingRow label="Recovery codes" description={`${data.second_factor.recovery_codes_left} of 10 left`}>
              <Button variant="outline" onClick={() => setOpen("codes")}>
                New codes
              </Button>
            </SettingRow>
          )}
          {[...providers].map(([id, name]) => (
            <SettingRow
              key={id}
              label={
                <WithDot
                  capitals
                  dot={
                    <HoverTip
                      label={connected.has(id) ? "Connected" : "Not connected"}
                      content={<StatusDot online={connected.has(id)} />}
                    />
                  }
                >
                  {name}
                </WithDot>
              }
              description={
                connected.get(id)?.email && (
                  <span className="block truncate" title={connected.get(id)!.email!}>
                    {connected.get(id)!.email}
                  </span>
                )
              }
            >
              {connected.has(id) ? (
                <Button variant="outline" onClick={() => setOpen({ disconnect: { id, name } })}>
                  Disconnect
                </Button>
              ) : (
                <Button variant="outline" onClick={() => setOpen({ connect: { id, name } })}>
                  Connect
                </Button>
              )}
            </SettingRow>
          ))}
        </>
      )}
      {open === "password" && data && (
        <PasswordDialog has={data.password} factor={data.second_factor.on} close={close} />
      )}
      {(open === "off" || open === "codes") && <CodeDialog what={open} close={close} />}
      {open === "setup" && data && <SetupDialog password={data.password} close={close} />}
      {typeof open === "object" && "connect" in open && data && (
        <ConnectDialog
          provider={open.connect}
          proof={{ password: data.password, code: data.second_factor.on }}
          close={close}
        />
      )}
      {typeof open === "object" && "disconnect" in open && (
        <ConfirmAction
          open
          onOpenChange={(next) => !next && close()}
          title={`Disconnect ${open.disconnect.name}?`}
          description="You can no longer sign in with it."
          action="Disconnect"
          pending="Disconnecting…"
          mutation={{
            mutationFn: () => accountCall("DELETE", `methods/${encodeURIComponent(open.disconnect.id)}`),
            onSuccess: close,
          }}
        />
      )}
    </Section>
  )
}

/** The password, where there is one, then the key and its first code. */
function SetupDialog({ password, close }: { password: boolean; close: () => void }) {
  const title = "Set up a second factor"
  const { ready, value, fields } = useProof({ password, code: false })
  const [made, setMade] = useState<FactorSetup>()
  if (password && !made)
    return (
      <FormDialog
        title={title}
        action="Continue"
        pending="Continuing…"
        close={close}
        valid={ready}
        run={async () => {
          setMade(await setupFactor(value))
          return false
        }}
      >
        {fields}
      </FormDialog>
    )
  return (
    <Dialog open onOpenChange={(next) => !next && close()}>
      <DialogContent className="max-h-[90svh] gap-4 overflow-y-auto sm:max-w-sm">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
        </DialogHeader>
        <SecondFactorSetup made={made} onDone={close} />
      </DialogContent>
    </Dialog>
  )
}

/** The proof, then the provider's own page. */
function ConnectDialog({ provider, proof, close }: { provider: Provider; proof: SignInProof; close: () => void }) {
  const { ready, value, fields } = useProof(proof)
  return (
    <FormDialog
      title={`Connect ${provider.name}`}
      action="Continue"
      pending="Continuing…"
      close={close}
      valid={ready}
      run={() => startProvider(provider.id, "connect", "/account", value).then(() => false)}
    >
      {(error) => (
        <>
          {fields(error)}
          <p className="text-sm text-muted-foreground">You go on at {provider.name}.</p>
        </>
      )}
    </FormDialog>
  )
}

/** Passkeys, each in place of the password and the second factor. One that also opens the vault stops doing that with it. */
export function PasskeysSection() {
  const list = useApiQuery(signInPasskeysQuery)
  const methods = useApiQuery(signInMethodsQuery).data
  const options = useApiQuery(signInOptionsQuery).data
  const vault = useVaultPasskeys()
  const opensVault = (id: string) => vault.data?.passkeys.some((passkey) => passkey.id === id)
  const remove = async (id: string) => {
    const inVault = opensVault(id)
    const left = await passkeyServer.remove(id) // first: the server keeps the last way in
    if (inVault) {
      await removePasskey(id).catch((error) => errorToast("Couldn’t remove the passkey from your vault", error))
      void vault.refetch()
    }
    return left
  }
  return (
    <SignInPasskeys
      query={list}
      queryKey={signInPasskeysQuery.queryKey}
      server={{ ...passkeyServer, remove }}
      proof={methods && { password: methods.password, code: methods.second_factor.on }}
      on={options?.passkeys}
      removeSays={(id) =>
        opensVault(id)
          ? "You can no longer sign in or unlock your vault with it."
          : "You can no longer sign in with it."
      }
    />
  )
}

/** A change asks for the present password; a first password, with the second factor on, for a code. */
function PasswordDialog({ has, factor, close }: { has: boolean; factor: boolean; close: () => void }) {
  const [current, setCurrent] = useState("")
  const [next, setNext] = useState("")
  const [code, setCode] = useState("")
  const title = has ? "Change password" : "Set a password"
  const proven = has ? current !== "" : !factor || code !== ""
  return (
    <FormDialog
      title={title}
      action={title}
      pending={has ? "Changing password…" : "Setting a password…"}
      close={close}
      valid={proven && next !== ""}
      run={() =>
        accountCall("PUT", "password", {
          password: next,
          ...(has ? { current_password: current } : factor && { code }),
        })
      }
    >
      {(error) => (
        <>
          {has && (
            <TextField
              label="Current password"
              type="password"
              autoComplete="current-password"
              required
              value={current}
              onChange={setCurrent}
            />
          )}
          <NewPassword label="New password" value={next} onChange={setNext} />
          {!has && factor && <CodeField value={code} onChange={setCode} error={error} />}
        </>
      )}
    </FormDialog>
  )
}

/** Turning the second factor off, or new recovery codes: both ask for a code first. */
function CodeDialog({ what, close }: { what: "off" | "codes"; close: () => void }) {
  const [code, setCode] = useState("")
  const make = useMutation({ mutationFn: () => accountCall<Codes>("POST", "second-factor/recovery-codes", { code }) })
  const field = (error: Error | null) => <CodeField recovery autoFocus value={code} onChange={setCode} error={error} />
  if (what === "off")
    return (
      <FormDialog
        title="Turn off the second factor"
        action="Turn off"
        pending="Turning off…"
        destructive
        close={close}
        valid={code !== ""}
        run={() => accountCall("POST", "second-factor/turn-off", { code })}
      >
        {field}
      </FormDialog>
    )
  return (
    <Dialog open onOpenChange={(next) => !next && close()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>New recovery codes</DialogTitle>
        </DialogHeader>
        {make.data ? (
          <>
            <p className="text-sm text-muted-foreground">The old ones no longer work. These are not shown again.</p>
            <RecoveryCodes codes={make.data.recovery_codes} />
            <DialogFooter>
              <Button size="lg" onClick={close}>
                I saved them
              </Button>
            </DialogFooter>
          </>
        ) : (
          <form
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              make.mutate()
            }}
          >
            {field(make.error)}
            <Failed error={make.error} />
            <DialogFooter>
              <Button type="button" size="lg" variant="outline" onClick={close}>
                Cancel
              </Button>
              <Button type="submit" size="lg" disabled={!code || make.isPending}>
                {make.isPending ? "Creating…" : "New codes"}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}

/** Every sign-in of the account, in the browser, pb and the phone app, grouped on the server. */
export function SignInSessionsSection() {
  const pages = usePageParam("")
  const sessions = useApiQuery(signInSessionsQuery(pages.page))
  const queryClient = useQueryClient()
  const rows = sessions.data?.items.map(signInSessionRow)
  const total = sessions.data?.total ?? 0
  return (
    <SessionsList
      rows={rows}
      error={sessions.error}
      retry={() => sessions.refetch()}
      page={sessions.data?.page ?? pages.page}
      pageSize={signInSessionsPageSize}
      total={total}
      go={pages.go}
      showSignOutOthers={total > 1 || (total === 1 && Boolean(rows?.[0] && !rows[0].current))}
      signOutOthersDescription="It has to sign in again."
      signOutOneDescription={(row) => (row.count > 1 ? "They have to sign in again." : "It has to sign in again.")}
      onSignOut={(row) =>
        accountCall("DELETE", `sessions/${encodeURIComponent(row.ids[0])}${row.count > 1 ? "?group=1" : ""}`)
      }
      onSignOutOthers={() => accountCall("POST", "sessions/revoke-others")}
      onSignedOut={() => queryClient.invalidateQueries({ queryKey: ["sign-in-sessions"] })}
    />
  )
}
