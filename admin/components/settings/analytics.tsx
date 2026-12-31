"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Button } from "@/components/button"
import { ErrorBlock } from "@/components/error-block"
import { TextField } from "@/components/fields"
import { Facts, FactSkeleton, NeedsAttention, Panel } from "@/components/page"
import { ActionMenu, type DialogControl } from "@/components/row-menu"
import { Skeleton } from "@/components/ui/skeleton"
import { operatorAction, useApiQuery, type Schemas } from "@/lib/api"
import { useCount } from "@/lib/last-count"
import { useEditing } from "@/lib/use-editing"

type Saved = Schemas["Analytics"]

const path = "/v1/admin/settings/analytics"
const target = "analytics"

/** Where the numbers of the Analytics page come from: this server's own counters, or a PostHog project an admin connected. */
export function Analytics() {
  const query = useApiQuery<Saved>(["analytics-project"], path)
  const [editing, setEditing] = useEditing(query)
  const saved = query.data
  const connected = useCount("posthog", saved && Number(Boolean(saved.events_host || saved.host))) > 0
  return (
    <Panel
      title="Analytics"
      action={
        connected ? (
          !saved ? (
            <Skeleton className="size-8" />
          ) : (
            <ActionMenu
              label="Analytics actions"
              actions={[
                { key: "change", label: "Change", onSelect: () => setEditing(true) },
                {
                  key: "remove",
                  label: "Remove",
                  destructive: true,
                  dialog: (control) => <RemoveDialog {...control} saved={saved} />,
                },
              ]}
            />
          )
        ) : (
          <Button size="lg" disabled={!saved} onClick={() => setEditing(true)}>
            Connect PostHog
          </Button>
        )
      }
    >
      {query.isError && !saved ? (
        <ErrorBlock what="the analytics settings" error={query.error} retry={() => query.refetch()} />
      ) : (
        <>
          <NeedsAttention
            name="analytics-key"
            ready={Boolean(saved)}
            items={[
              saved?.key_lost && {
                key: "key",
                title: "The saved personal API key can no longer be read",
                detail: "The Analytics page has no numbers until you enter it again or remove PostHog.",
                action: (
                  <Button size="lg" variant="outline" onClick={() => setEditing(true)}>
                    Enter key
                  </Button>
                ),
              },
            ]}
          />
          <Facts
            single
            rows={[
              ["Events go to", saved ? saved.events_host || "Not set" : <FactSkeleton key="to" />],
              [
                "Numbers come from",
                !saved ? (
                  <FactSkeleton key="from" />
                ) : saved.host ? (
                  `${saved.host}, project ${saved.project_id}`
                ) : (
                  "This server"
                ),
              ],
            ]}
          />
        </>
      )}
      {saved && editing && <EditDialog open onOpenChange={setEditing} saved={saved} />}
    </Panel>
  )
}

const origin = (text: string) => text.trim().replace(/\/$/, "").toLowerCase()

function EditDialog({ saved, ...control }: DialogControl & { saved: Saved }) {
  const [eventsHost, setEventsHost] = useState(saved.events_host)
  const [eventsKey, setEventsKey] = useState(saved.events_key)
  const [host, setHost] = useState(saved.host)
  const [project, setProject] = useState(saved.project_id)
  const [key, setKey] = useState("")
  // The server keeps the personal key only for the PostHog it was entered for.
  const keeps = !saved.key_lost && saved.host !== "" && origin(host) === origin(saved.host)
  const all = (...values: string[]) => values.every((v) => v.trim() !== "")
  const none = (...values: string[]) => values.every((v) => v.trim() === "")
  const sends = all(eventsHost, eventsKey)
  const reads = all(host, project) && (keeps || key !== "")
  const valid = (sends || reads) && (sends || none(eventsHost, eventsKey)) && (reads || none(host, project, key))
  return (
    <ActionDialog
      {...control}
      title="Connect PostHog"
      target={target}
      submitLabel="Save"
      pendingLabel="Saving…"
      valid={valid}
      run={(h) =>
        operatorAction("PUT", path, h, {
          events_host: eventsHost.trim(),
          events_key: eventsKey.trim(),
          host: host.trim(),
          project_id: project.trim(),
          personal_key: key.trim(),
        })
      }
    >
      <TextField
        label="Events go to"
        type="url"
        placeholder="https://eu.i.posthog.com"
        value={eventsHost}
        onChange={setEventsHost}
      />
      <TextField label="Project API key" placeholder="phc_…" value={eventsKey} onChange={setEventsKey} />
      <TextField
        label="Numbers come from"
        type="url"
        placeholder="https://eu.posthog.com"
        value={host}
        onChange={setHost}
      />
      <TextField label="Project ID" placeholder="12345" value={project} onChange={setProject} />
      <TextField
        label="Personal API key"
        type="password"
        autoComplete="new-password"
        optional={keeps}
        hint={keeps ? "Leave it empty to keep the saved one." : undefined}
        value={key}
        onChange={setKey}
      />
    </ActionDialog>
  )
}

const RemoveDialog = ({ saved, ...control }: DialogControl & { saved: Saved }) => (
  <ActionDialog
    {...control}
    title="Remove PostHog?"
    description={`No more events are sent, and the Analytics page shows this server’s own numbers.${
      saved.host ? " The days PostHog was connected can show lower numbers." : ""
    }`}
    target={target}
    destructive
    submitLabel="Remove"
    pendingLabel="Removing…"
    run={(h) => operatorAction("DELETE", path, h)}
  />
)
