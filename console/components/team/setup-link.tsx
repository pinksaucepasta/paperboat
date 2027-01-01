"use client"

import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import { cancelSetupLink, createSetupLink, type TeamIdentity } from "@/lib/identity"
import { Button } from "@/components/button"
import { CommandBlock } from "@/components/command-block"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Failed } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { ConfirmAction } from "@/components/list-toolbar"
import { Row, Section } from "@/components/section"
import { useSaveIdentity } from "@/components/team/team-security"
import { Time } from "@/components/time"

export const setupLinkAbout = {
  title: "Setup link",
  body: "Lets your IT person connect the company sign-in and directory sync without a Paperboat account.",
}

/** A link for somebody at the company who sets up the sign-in and the directory without an account here. */
export function SetupLink({ team, link }: { team: string; link: TeamIdentity["setup_link"] }) {
  const save = useSaveIdentity(team)
  const [open, setOpen] = useState<"create" | "cancel">()
  return (
    <Section
      title="Setup link"
      info={setupLinkAbout}
      action={
        <span className="flex gap-2">
          {link && (
            <Button variant="outline" onClick={() => setOpen("cancel")}>
              Cancel link
            </Button>
          )}
          <Button variant="outline" onClick={() => setOpen("create")}>
            {link ? "New link" : "Send a setup link"}
          </Button>
        </span>
      }
    >
      {link && (
        <>
          <Row label="Made by">{link.made_by}</Row>
          <Row label="Works until">
            <Time iso={link.expires_at} />
          </Row>
          <Row label="Opened">
            {link.opened_at ? <Time iso={link.opened_at} /> : <span className="text-muted-foreground">Not yet</span>}
          </Row>
        </>
      )}
      {open === "create" && <NewLink team={team} replaces={Boolean(link)} close={() => setOpen(undefined)} />}
      <ConfirmAction
        open={open === "cancel"}
        onOpenChange={(on) => !on && setOpen(undefined)}
        title="Cancel the setup link?"
        description="Its page stops working. What was set up with it stays, also a token for directory sync."
        action="Cancel link"
        pending="Cancelling…"
        mutation={{ mutationFn: () => cancelSetupLink(team), onSuccess: save }}
      />
    </Section>
  )
}

function NewLink({ team, replaces, close }: { team: string; replaces: boolean; close: () => void }) {
  const save = useSaveIdentity(team)
  const [email, setEmail] = useState("")
  const create = useMutation({
    mutationFn: () => createSetupLink(team, email.trim()),
    onSuccess: ({ status }) => save(status),
  })
  const made = create.data
  return (
    <Dialog open onOpenChange={(on) => !on && !create.isPending && close()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{made ? "Setup link" : "Send a setup link"}</DialogTitle>
        </DialogHeader>
        {made ? (
          <>
            <CommandBlock command={made.url} label="Copy link" />
            <p className="text-sm text-muted-foreground">
              {email.trim() ? `Sent to ${email.trim()}. ` : ""}It works for 7 days and is shown only now.
            </p>
            <DialogFooter>
              <Button size="lg" onClick={close}>
                Done
              </Button>
            </DialogFooter>
          </>
        ) : (
          <form
            className="flex min-w-0 flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              create.mutate()
            }}
          >
            <TextField
              label="Email of your IT person"
              type="email"
              optional
              hint="Without one you only get the link to copy."
              autoComplete="off"
              value={email}
              onChange={setEmail}
            />
            {replaces && <p className="text-sm text-muted-foreground">The link from before stops working.</p>}
            <Failed error={create.error} />
            <DialogFooter>
              <Button type="button" size="lg" variant="outline" disabled={create.isPending} onClick={close}>
                Cancel
              </Button>
              <Button type="submit" size="lg" disabled={create.isPending}>
                {create.isPending ? "Creating…" : "Create link"}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}
