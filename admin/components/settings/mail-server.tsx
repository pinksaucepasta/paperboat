"use client"

import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Button } from "@/components/button"
import { ErrorBlock } from "@/components/error-block"
import { Failed } from "@/components/error-reference"
import { ChoiceField, TextField } from "@/components/fields"
import { Facts, FactSkeleton, NeedsAttention, Panel } from "@/components/page"
import { ActionMenu, type DialogControl } from "@/components/row-menu"
import { Skeleton } from "@/components/ui/skeleton"
import { act, operatorAction, useApiQuery, type Schemas } from "@/lib/api"
import { useCount } from "@/lib/last-count"
import { useEditing } from "@/lib/use-editing"

type Settings = Schemas["MailServer"]

const path = "/v1/admin/settings/mail"
const target = "mail-server"
const ports = [
  { value: "587", label: "587 (STARTTLS)" },
  { value: "465", label: "465 (TLS)" },
]

/** The mail server every invitation and notice goes out through; a change holds from the next mail on. */
export function MailServer() {
  const query = useApiQuery<Settings>(["mail-server"], path)
  const [editing, setEditing] = useEditing(query)
  const test = useMutation({ mutationFn: () => act<{ sent_to: string }>("POST", `${path}/test`, target) })
  const mail = query.data
  const on = useCount("mail", mail && Number(mail.on), 1) > 0
  return (
    <Panel
      title="Mail"
      action={
        on ? (
          <div className="flex items-center gap-2">
            <Button size="lg" variant="outline" disabled={!mail || test.isPending} onClick={() => test.mutate()}>
              {test.isPending ? "Sending…" : "Send test mail"}
            </Button>
            {!mail ? (
              <Skeleton className="size-8" />
            ) : (
              <ActionMenu
                label="Mail server actions"
                actions={[
                  { key: "change", label: "Change", onSelect: () => setEditing(true) },
                  {
                    key: "remove",
                    label: "Remove",
                    destructive: true,
                    dialog: (control) => <RemoveDialog {...control} onDone={test.reset} />,
                  },
                ]}
              />
            )}
          </div>
        ) : (
          <Button size="lg" disabled={!mail} onClick={() => setEditing(true)}>
            Set mail server
          </Button>
        )
      }
    >
      {query.isError && !mail ? (
        <ErrorBlock what="the mail server" error={query.error} retry={() => query.refetch()} />
      ) : !on ? (
        <p className="text-sm text-muted-foreground">
          This server sends no mail. Invitations and notices show only in Paperboat until you set a mail server.
        </p>
      ) : (
        <>
          <NeedsAttention
            name="mail-password"
            ready={Boolean(mail)}
            items={[
              mail?.password_lost && {
                key: "password",
                title: "The saved password can no longer be read",
                detail: "No mail goes out until you enter it again.",
                action: (
                  <Button size="lg" variant="outline" onClick={() => setEditing(true)}>
                    Enter password
                  </Button>
                ),
              },
            ]}
          />
          <Facts
            single
            rows={[
              ["Mail server", mail ? `${mail.host}, port ${mail.port}` : <FactSkeleton key="h" />],
              ["User name", mail ? mail.username : <FactSkeleton key="u" />],
              ["Sender", mail ? mail.sender : <FactSkeleton key="s" />],
            ]}
          />
        </>
      )}
      {test.data && (
        <p role="status" className="text-sm wrap-anywhere text-muted-foreground">
          The mail server took a test mail to {test.data.sent_to}.
        </p>
      )}
      <Failed error={test.error} />
      {mail && editing && <EditDialog open onOpenChange={setEditing} saved={mail} onDone={test.reset} />}
    </Panel>
  )
}

function EditDialog({ saved, onDone, ...control }: DialogControl & { saved: Settings; onDone: () => void }) {
  const [host, setHost] = useState(saved.host ?? "")
  const [port, setPort] = useState(String(saved.port ?? 587))
  const [username, setUsername] = useState(saved.username ?? "")
  const [password, setPassword] = useState("")
  const [sender, setSender] = useState(saved.sender ?? "")
  // The server keeps a password only for the host it was entered for.
  const keeps = saved.on && !saved.password_lost && host.trim().toLowerCase() === saved.host?.toLowerCase()
  return (
    <ActionDialog
      {...control}
      title={saved.on ? "Change the mail server" : "Set a mail server"}
      target={target}
      submitLabel="Save"
      pendingLabel="Saving…"
      valid={[host, username, sender].every((v) => v.trim() !== "") && (keeps || password !== "")}
      run={(h) =>
        operatorAction("PUT", path, h, {
          host: host.trim(),
          port: Number(port),
          username: username.trim(),
          password,
          sender: sender.trim(),
        })
      }
      onDone={onDone}
    >
      <TextField label="Mail server" lowercase placeholder="smtp.example.com" value={host} onChange={setHost} />
      <ChoiceField label="Port" value={port} options={ports} onChange={setPort} />
      <TextField label="User name" autoComplete="off" spellCheck={false} value={username} onChange={setUsername} />
      <TextField
        label="Password"
        type="password"
        autoComplete="new-password"
        optional={keeps}
        hint={keeps ? "Leave it empty to keep the saved one." : undefined}
        value={password}
        onChange={setPassword}
      />
      <TextField label="Sender" placeholder="paperboat@example.com" value={sender} onChange={setSender} />
    </ActionDialog>
  )
}

const RemoveDialog = ({ onDone, ...control }: DialogControl & { onDone: () => void }) => (
  <ActionDialog
    {...control}
    title="Remove the mail server?"
    description="This server then sends no mail. Mail that still waits is dropped."
    target={target}
    destructive
    submitLabel="Remove"
    pendingLabel="Removing…"
    run={(h) => operatorAction("DELETE", path, h)}
    onDone={onDone}
  />
)
