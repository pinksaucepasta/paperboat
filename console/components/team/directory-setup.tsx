"use client"

import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import { createScimToken, saveGoogle } from "@/lib/identity"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Failed } from "@/components/error-reference"
import { ChoiceField, LongField } from "@/components/fields"
import { CommandBlock } from "@/components/command-block"
import { OneTimeSecret } from "@/components/one-time-secret"
import { useSaveIdentity } from "@/components/team/team-security"

type Provider = "okta" | "microsoft" | "google" | "other"
const providers: { value: Provider; label: string }[] = [
  { value: "okta", label: "Okta" },
  { value: "microsoft", label: "Microsoft Entra ID" },
  { value: "google", label: "Google Workspace" },
  { value: "other", label: "Other" },
]

/** What each provider calls things, from their own admin pages. */
const steps: Record<Provider, string[]> = {
  okta: [
    "In the Okta admin console open Applications, choose Browse App Catalog and add SCIM 2.0 Test App (OAuth Bearer Token).",
    "Under Provisioning choose Configure API Integration. Enter the address as Base URL and the token as API Token.",
    "Under Provisioning, To App, turn on creating, updating and deactivating users.",
    "Assign the people and groups who use Paperboat, and add the groups under Push Groups.",
  ],
  microsoft: [
    "In the Microsoft Entra admin center open Enterprise applications, choose New application and create your own.",
    "Under Provisioning choose Automatic. Enter the address as Tenant URL and the token as Secret Token, then test the connection.",
    "Under Users and groups add the people and groups who use Paperboat.",
    "Under Provisioning turn the status on.",
  ],
  google: [
    "In the Google Cloud console create a project and turn on the Admin SDK API.",
    "Create a service account there, and under Keys add a key of the type JSON.",
    "In the Google Admin console, under Account, Admin roles, create a role with the Admin API rights Users Read and Groups Read.",
    "Assign this role to the service account.",
  ],
  other: [
    "Turn on SCIM 2.0 at your provider.",
    "Enter the address and the token. If it asks for a password, use the token and any user name.",
    "Let it send people and groups.",
  ],
}

function Steps({ provider }: { provider: Provider }) {
  return (
    <ol className="flex flex-col gap-2 text-sm">
      {steps[provider].map((step, index) => (
        <li key={step} className="flex gap-2">
          <span className="text-muted-foreground tabular-nums">{index + 1}.</span>
          {step}
        </li>
      ))}
    </ol>
  )
}

/** Chooses the provider, then shows its steps with the values to enter there, or takes Google's key. */
export function DirectorySetup({ team, google, close }: { team: string; google: boolean; close: () => void }) {
  const save = useSaveIdentity(team)
  const [provider, setProvider] = useState<Provider>(google ? "google" : "okta")
  const [key, setKey] = useState("")
  const create = useMutation({
    mutationFn: () => createScimToken(team),
    onSuccess: ({ status }) => save(status),
  })
  const connect = useMutation({
    mutationFn: () => saveGoogle(team, key.trim()),
    onSuccess: (next) => {
      save(next)
      close()
    },
  })
  const made = create.data
  const pending = create.isPending || connect.isPending
  const isGoogle = provider === "google"
  return (
    <Dialog open onOpenChange={(open) => !open && !pending && !made && close()}>
      <DialogContent className="gap-4 sm:max-w-lg" showCloseButton={!made}>
        <DialogHeader>
          <DialogTitle>{google ? "New Google key" : "Set up directory sync"}</DialogTitle>
        </DialogHeader>
        {made ? (
          <>
            <CommandBlock command={made.base_url} label="Copy address" />
            <OneTimeSecret secrets={[{ label: "Token", value: made.token, copyLabel: "Copy token" }]} onDone={close}>
              <Steps provider={provider} />
            </OneTimeSecret>
          </>
        ) : (
          <form
            className="flex min-w-0 flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (isGoogle) connect.mutate()
              else create.mutate()
            }}
          >
            {!google && (
              <ChoiceField
                label="Your provider"
                value={provider}
                onChange={(next) => setProvider(next as Provider)}
                options={providers}
              />
            )}
            {isGoogle && (
              <>
                <Steps provider="google" />
                <LongField
                  label="Key file"
                  hint="If Google blocks new keys, your organization’s admin turns off the policy “Disable service account key creation” for this project."
                  placeholder={'{ "type": "service_account", … }'}
                  className="max-h-40 font-mono text-xs"
                  rows={5}
                  autoComplete="off"
                  spellCheck={false}
                  value={key}
                  onChange={setKey}
                />
              </>
            )}
            <Failed error={isGoogle ? connect.error : create.error} />
            <DialogFooter>
              <Button type="button" size="lg" variant="outline" disabled={pending} onClick={close}>
                Cancel
              </Button>
              <Button type="submit" size="lg" disabled={pending || (isGoogle && !key.trim())}>
                {pending ? (isGoogle ? "Connecting…" : "Creating…") : isGoogle ? "Connect" : "Continue"}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}
