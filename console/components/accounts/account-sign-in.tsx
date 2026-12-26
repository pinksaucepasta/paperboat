"use client"

import { StatusDot } from "@/components/status-dot"
import { HoverTip } from "@/components/hover-tip"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import {
  accountCall,
  signInMethodsQuery,
  signInOptionsQuery,
  signInSessionsQuery,
  startProvider,
  type RecoveryCodes as Codes,
  type SignInSession,
} from "@/lib/accounts"
import { useApiQuery } from "@/lib/api"
import { Failed } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { NewPassword } from "@/components/new-password"
import { SecondFactorSetup } from "@/components/accounts/second-factor"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { RecoveryCodes } from "@/components/recovery-codes"
import { Section, SettingRow } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { CodeField } from "@/components/code-field"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Skeleton } from "@/components/ui/skeleton"

type Open = "password" | "setup" | "off" | "codes" | { disconnect: { id: string; name: string } }

/** How you sign in to a server with its own accounts: password, second factor and connected providers. */
export function SignInMethodsSection() {
  const methods = useApiQuery(signInMethodsQuery)
  const options = useApiQuery(signInOptionsQuery)
  const queryClient = useQueryClient()
  const [open, setOpen] = useState<Open>()
  const connect = useMutation({ mutationFn: (id: string) => startProvider(id, "connect", "/account") })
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
  return (
    <Section title="Sign-in">
      {!data && methods.isError ? (
        <LoadError what="how you sign in" error={methods.error} retry={() => methods.refetch()} />
      ) : !data ? (
        <>
          <SettingRow label="Password">
            <Skeleton className="h-7 w-20" />
          </SettingRow>
          <SettingRow label="Second factor">
            <Skeleton className="h-7 w-20" />
          </SettingRow>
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
                <span className="flex items-center gap-2">
                  {name}
                  <HoverTip
                    label={connected.has(id) ? "Connected" : "Not connected"}
                    content={<StatusDot online={connected.has(id)} />}
                  />
                </span>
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
                <Button variant="outline" disabled={connect.isPending} onClick={() => connect.mutate(id)}>
                  Connect
                </Button>
              )}
            </SettingRow>
          ))}
          <Failed error={connect.error} />
        </>
      )}
      {open === "password" && data && (
        <PasswordDialog has={data.password} factor={data.second_factor.on} close={close} />
      )}
      {(open === "off" || open === "codes") && <CodeDialog what={open} close={close} />}
      {open === "setup" && (
        <Dialog open onOpenChange={(next) => !next && close()}>
          <DialogContent className="max-h-[90svh] gap-4 overflow-y-auto sm:max-w-sm">
            <DialogHeader>
              <DialogTitle>Set up a second factor</DialogTitle>
            </DialogHeader>
            <SecondFactorSetup onDone={close} />
          </DialogContent>
        </Dialog>
      )}
      {typeof open === "object" && (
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

function FormDialog({
  title,
  action,
  pending,
  run,
  close,
  valid,
  destructive,
  children,
}: {
  title: string
  action: string
  pending: string
  run: () => Promise<unknown>
  close: () => void
  valid: boolean
  destructive?: boolean
  /** The fields; a code field needs to know what failed. */
  children: (error: Error | null) => React.ReactNode
}) {
  const submit = useMutation({ mutationFn: run })
  return (
    <Dialog open onOpenChange={(next) => !next && !submit.isPending && close()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            submit.mutate(undefined, { onSuccess: close })
          }}
        >
          {children(submit.error)}
          <Failed error={submit.error} />
          <DialogFooter>
            <Button type="button" size="lg" variant="outline" disabled={submit.isPending} onClick={close}>
              Cancel
            </Button>
            <Button
              type="submit"
              size="lg"
              variant={destructive ? "destructive" : "default"}
              disabled={!valid || submit.isPending}
            >
              {submit.isPending ? pending : action}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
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

/** Every sign-in of the account, in the browser, pb and the phone app. */
export function SignInSessionsSection() {
  const sessions = useApiQuery(signInSessionsQuery)
  const queryClient = useQueryClient()
  const [ending, setEnding] = useState<SignInSession | "others">()
  const rows = sessions.data
  return (
    <Section
      title="Where you’re signed in"
      action={
        rows && rows.length > 1 ? (
          <Button variant="outline" size="lg" onClick={() => setEnding("others")}>
            Sign out others
          </Button>
        ) : undefined
      }
    >
      {!rows && sessions.isError ? (
        <LoadError what="your sign-ins" error={sessions.error} retry={() => sessions.refetch()} />
      ) : !rows ? (
        <div className="flex min-h-12 items-center border-b border-divider">
          <Skeleton className="h-4 w-48" />
        </div>
      ) : (
        rows.map((session) => (
          <div
            key={session.session_id}
            className="flex min-h-12 items-center justify-between gap-4 border-b border-divider text-sm"
          >
            <div className="flex min-w-0 flex-1 items-baseline gap-3 max-sm:flex-col max-sm:items-start max-sm:gap-0 max-sm:py-2">
              <span className="max-w-full truncate font-medium">
                {session.client || "Unknown browser"}
                {session.current && " (this one)"}
              </span>
              {session.address && (
                <span className="hidden truncate text-muted-foreground sm:inline">{session.address}</span>
              )}
              <span className="shrink-0 text-muted-foreground sm:ml-auto">
                {session.last_seen_at ? "used " : "since "}
                <Time iso={session.last_seen_at ?? session.created_at} relative />
              </span>
            </div>
            {session.current ? (
              <form action="/auth/sign-out" method="post">
                <Button type="submit" variant="outline">
                  Sign out
                </Button>
              </form>
            ) : (
              <Button variant="outline" onClick={() => setEnding(session)}>
                Sign out
              </Button>
            )}
          </div>
        ))
      )}
      {ending && (
        <ConfirmAction
          open
          onOpenChange={(next) => !next && setEnding(undefined)}
          title={ending === "others" ? "Sign out everywhere else?" : `Sign out ${ending.client || "this browser"}?`}
          description="It has to sign in again."
          action="Sign out"
          pending="Signing out…"
          mutation={{
            mutationFn: () =>
              ending === "others"
                ? accountCall("POST", "sessions/revoke-others")
                : accountCall("DELETE", `sessions/${encodeURIComponent(ending.session_id)}`),
            onSuccess: () => {
              setEnding(undefined)
              void queryClient.invalidateQueries({ queryKey: signInSessionsQuery.queryKey })
            },
          }}
        />
      )}
    </Section>
  )
}
