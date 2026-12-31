"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Button } from "@/components/button"
import { ErrorBlock } from "@/components/error-block"
import { TextField } from "@/components/fields"
import { Facts, FactSkeleton, Panel } from "@/components/page"
import type { DialogControl } from "@/components/row-menu"
import { operatorAction, useApiQuery, useFeature, type Schemas } from "@/lib/api"
import { useEditing } from "@/lib/use-editing"

type Saved = Schemas["Links"]

const path = "/v1/admin/settings/links"

/** Where people get help and read the privacy policy and the status page: the console, the app and mails show them. */
export function Links() {
  const query = useApiQuery<Saved>(["links"], path)
  const [editing, setEditing] = useEditing(query)
  const links = query.data
  return (
    <Panel
      title="Links"
      action={
        <Button size="lg" variant="outline" disabled={!links} onClick={() => setEditing(true)}>
          Change
        </Button>
      }
    >
      {query.isError && !links ? (
        <ErrorBlock what="the links" error={query.error} retry={() => query.refetch()} />
      ) : (
        <Facts
          single
          rows={[
            ["Support email", links ? links.support_email || "Not set" : <FactSkeleton key="support_email" />],
            ["Privacy policy", links ? links.privacy_url || "Not set" : <FactSkeleton key="privacy_url" />],
            ["Status page", links ? links.status_url || "Not set" : <FactSkeleton key="status_url" />],
          ]}
        />
      )}
      {links && editing && <EditDialog open onOpenChange={setEditing} saved={links} />}
    </Panel>
  )
}

const https = (text: string) => text === "" || /^https:\/\/[^\s/]/.test(text)

function EditDialog({ saved, ...control }: DialogControl & { saved: Saved }) {
  const sells = !useFeature("own_accounts")
  const [email, setEmail] = useState(saved.support_email)
  const [privacy, setPrivacy] = useState(saved.privacy_url)
  const [status, setStatus] = useState(saved.status_url)
  const links = { support_email: email.trim(), privacy_url: privacy.trim(), status_url: status.trim() }
  const valid = https(links.privacy_url) && https(links.status_url) && !(sells && !links.privacy_url)
  return (
    <ActionDialog
      {...control}
      title="Change links"
      target="links"
      submitLabel="Save"
      pendingLabel="Saving…"
      valid={valid}
      run={(h) => operatorAction("PUT", path, h, links)}
    >
      <TextField label="Support email" type="email" placeholder="help@example.com" value={email} onChange={setEmail} />
      <TextField label="Privacy policy" type="url" placeholder="https://" value={privacy} onChange={setPrivacy} />
      <TextField label="Status page" type="url" placeholder="https://" value={status} onChange={setStatus} />
    </ActionDialog>
  )
}
