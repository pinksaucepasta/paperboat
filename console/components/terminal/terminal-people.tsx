"use client"

import { DotsThreeVerticalIcon, XIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { ApiError, useApiQuery } from "@/lib/api"
import { cn } from "@/lib/utils"
import { changeRole, codeAccessQuery, removeParticipant, terminalKeys, type CodeAccess } from "@/lib/terminal/queries"
import type { HostParticipant, TerminalSession } from "@/lib/terminal/use-terminal-connection"
import { StatusDot, WithDot } from "@/components/status-dot"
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
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/dropdown-menu"
import { ErrorMessage, errorToast } from "@/components/error-reference"

export const roleLabels = { owner: "Owner", interactive: "Can type", viewer: "Watching" } as const

/** One row per person (two tabs of the same account are one participant with two windows), and one for their AI agents. */
export type Person = {
  accountId: string
  role: HostParticipant["role"]
  windows: number
  /** An AI agent working for this person (pb mcp): the host marks its attachment ID. */
  agent: boolean
  since: string
  typing: boolean
  displayName?: string
  guest: boolean
  /** A guest named by their account, not by themselves. */
  signedIn: boolean
}

/**
 * Who is in a terminal: its machine says who is attached, and the server what to call them (`people`): the name, else for
 * the owner the email, and whether they came in with an account or with a join code ("guest").
 */
export function peopleIn(attached: HostParticipant[], session: TerminalSession): Person[] {
  const byAccount = new Map<string, Person>()
  for (const participant of attached) {
    const known = session.people?.find((person) => person.account_id === participant.account_id)
    const agent = participant.attachment_id.startsWith("agent_")
    const key = agent ? `agent:${participant.account_id}` : participant.account_id
    const existing = byAccount.get(key)
    if (existing) {
      existing.windows++
      existing.typing ||= !!participant.typing
      // One window that can type is a person who can type.
      if (existing.role === "viewer") existing.role = participant.role
      if (participant.connected_at < existing.since) existing.since = participant.connected_at
    } else {
      byAccount.set(key, {
        accountId: participant.account_id,
        role: participant.role,
        windows: 1,
        agent,
        since: participant.connected_at,
        typing: !!participant.typing,
        displayName: known?.display_name.trim() || known?.email?.trim() || undefined,
        guest: known?.kind === "guest",
        signedIn: !!known?.signed_in,
      })
    }
  }
  // Owner first, then whoever has been here longest.
  return [...byAccount.values()].sort(
    (a, b) => Number(b.role === "owner") - Number(a.role === "owner") || a.since.localeCompare(b.since),
  )
}

/**
 * The name shown for someone: "You", their name when the server sends one, "Owner" for who opened it, "Guest" for a code
 * join without a name, and a short stable tag as the last resort.
 */
export function personName(
  person: Pick<Person, "accountId" | "role" | "displayName" | "guest">,
  meId: string | undefined,
) {
  if (person.accountId === meId) return "You"
  if (person.displayName) return person.displayName
  if (person.role === "owner") return "Owner"
  if (person.guest) return "Guest"
  return `Participant ${person.accountId.slice(-4)}`
}

/** Their name in a question about them: a guest may have typed somebody else's. */
const nameToConfirm = (person: Person, meId: string | undefined) =>
  personName(person, meId) + (person.guest && person.displayName ? " (guest)" : "")

/** A letter tile, the same as the workspace switcher's, so people look like the rest of the console. */
export function PersonAvatar({ name, className }: { accountId?: string; name: string; className?: string }) {
  const letter =
    name === "You" || name === "Owner" || name === "Guest"
      ? name[0]
      : /^Participant /.test(name)
        ? name.at(-1)?.toUpperCase()
        : name[0]?.toUpperCase()
  return (
    <span
      aria-hidden
      className={cn(
        "flex size-6 shrink-0 items-center justify-center rounded-md bg-primary/12 text-[11px] font-semibold text-primary dark:text-foreground",
        className,
      )}
    >
      {letter}
    </span>
  )
}

/** The side panel of a terminal: who's here and what they can do. Sharing lives in Share. */
export function TerminalPeople({
  session,
  people,
  meId,
  onClose,
}: {
  session: TerminalSession
  /** Undefined until the machine has said who is in it. */
  people: Person[] | undefined
  /** Undefined for guests, who have no account. */
  meId: string | undefined
  onClose: () => void
}) {
  const isOwner = session.role === "owner"
  const queryClient = useQueryClient()
  const [removing, setRemoving] = useState<Person | null>(null)
  const [allowing, setAllowing] = useState<Person | null>(null)
  const change = useMutation({
    mutationFn: ({ person, role }: { person: Person; role: CodeAccess["role"] }) =>
      changeRole(session, person.accountId, role),
    onSuccess: async (updated, { role }) => {
      queryClient.setQueryData(terminalKeys.session(session.id), updated)
      if (role !== "viewer") return
      // Nobody types again by joining with the code: it lets new guests only watch from now on.
      const before = queryClient.getQueryData<CodeAccess>(terminalKeys.code(session.id))
      const code = await queryClient.fetchQuery(codeAccessQuery(session.id)).catch(() => undefined)
      if (code?.enabled && before?.role !== "viewer") toast.success("New guests can only watch now")
    },
    onError: (error) =>
      errorToast(
        error instanceof ApiError && error.code === "terminal_access_half_changed"
          ? "Their role is only partly changed"
          : "Their role wasn’t changed",
        error,
      ),
    // Share shows the same people.
    onSettled: () => queryClient.invalidateQueries({ queryKey: terminalKeys.policy(session.id) }),
  })

  return (
    <aside
      // Over the terminal on a phone, beside it from there up.
      className="flex w-80 shrink-0 flex-col border-l bg-background text-sm max-sm:absolute max-sm:inset-0 max-sm:z-20 max-sm:w-full max-sm:border-l-0"
      aria-label="People"
    >
      <div className="flex h-11 shrink-0 items-center gap-2 border-b border-divider pr-2 pl-4">
        <h2 className="flex-1 font-medium">
          People <span className="font-normal text-muted-foreground tabular-nums">{people?.length || ""}</span>
        </h2>
        <Button size="icon-lg" variant="ghost" aria-label="Close people" onClick={onClose}>
          <XIcon />
        </Button>
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto">
        {!people ? (
          <p className="px-4 py-3 text-muted-foreground">
            Can’t see who’s here until {session.target.name} is connected.
          </p>
        ) : (
          <ul className="divide-y divide-divider border-b border-divider">
            {people.map((person) => {
              const name = personName(person, meId)
              // Not the owner's own agent either.
              const removable = isOwner && person.accountId !== session.owner_account
              return (
                <li
                  key={`${person.accountId}:${person.agent}`}
                  className="group flex h-14 items-center gap-3 px-4 transition-colors hover:bg-surface has-data-popup-open:bg-surface"
                >
                  <PersonAvatar name={name} />
                  <span className="flex min-w-0 flex-1 flex-col">
                    <span className="flex h-[1lh] items-center">
                      <WithDot capitals dot={<StatusDot online />}>
                        <span className="truncate-x font-medium trim-cap">{name}</span>
                      </WithDot>
                    </span>
                    <span className="truncate text-xs text-muted-foreground">
                      {person.agent && "AI agent · "}
                      {roleLabels[person.role]}
                      {person.guest && " · Guest"}
                      {person.signedIn && " · Signed in"}
                      {!person.agent && person.windows > 1 && ` · ${person.windows} windows`}
                      {person.typing && " · Typing"}
                    </span>
                  </span>
                  {removable && (
                    <DropdownMenu>
                      <DropdownMenuTrigger
                        render={
                          <Button
                            variant="ghost"
                            size="icon-lg"
                            aria-label={`Actions for ${name}`}
                            className="text-muted-foreground opacity-0 group-hover:opacity-100 hover:text-foreground focus-visible:opacity-100 data-popup-open:opacity-100 pointer-coarse:opacity-100"
                          />
                        }
                      >
                        <DotsThreeVerticalIcon weight="bold" className="size-4" />
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end" className="w-48">
                        <DropdownMenuRadioGroup
                          value={person.role}
                          onValueChange={(role) =>
                            role === "interactive" ? setAllowing(person) : change.mutate({ person, role: "viewer" })
                          }
                        >
                          <DropdownMenuRadioItem value="viewer" closeOnClick disabled={change.isPending}>
                            Can watch
                          </DropdownMenuRadioItem>
                          <DropdownMenuRadioItem value="interactive" closeOnClick disabled={change.isPending}>
                            Can type
                          </DropdownMenuRadioItem>
                        </DropdownMenuRadioGroup>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem variant="destructive" onClick={() => setRemoving(person)}>
                          Remove from terminal
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  )}
                </li>
              )
            })}
          </ul>
        )}
        {people && people.length <= 1 && <p className="px-4 py-3 text-muted-foreground">No one else is here yet.</p>}
      </div>

      <AlertDialog open={!!allowing} onOpenChange={(next) => !next && setAllowing(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Let them type?</AlertDialogTitle>
            <AlertDialogDescription>
              {allowing && nameToConfirm(allowing, meId)} will be able to run commands on {session.target.name} as you.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={() => {
                if (allowing) change.mutate({ person: allowing, role: "interactive" })
                setAllowing(null)
              }}
            >
              Allow typing
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      {removing && (
        <RemoveParticipant
          session={session}
          person={removing}
          name={nameToConfirm(removing, meId)}
          onClose={() => setRemoving(null)}
        />
      )}
    </aside>
  )
}

function RemoveParticipant({
  session,
  person,
  name,
  onClose,
}: {
  session: TerminalSession
  person: Person
  name: string
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const { data: code } = useApiQuery({ ...codeAccessQuery(session.id), enabled: !person.guest })
  const remove = useMutation({
    mutationFn: () => removeParticipant(session, person.accountId),
    onSuccess: (updated) => {
      queryClient.setQueryData(terminalKeys.session(session.id), updated)
      toast.success(`${name} removed`)
      onClose()
    },
    onError: () => queryClient.invalidateQueries({ queryKey: terminalKeys.session(session.id) }),
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: terminalKeys.policy(session.id) })
      void queryClient.invalidateQueries({ queryKey: terminalKeys.code(session.id) })
    },
  })
  return (
    <AlertDialog open onOpenChange={(next) => !next && !remove.isPending && onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Remove {name}?</AlertDialogTitle>
          <AlertDialogDescription>
            {name} is disconnected{!person.guest && " and can’t rejoin until you share this terminal with them again"}.
            {(person.guest || code?.enabled) && " The join code stops working. People already here stay."}
          </AlertDialogDescription>
        </AlertDialogHeader>
        {remove.isError && (
          <p className="text-sm text-destructive">
            <ErrorMessage error={remove.error} />
          </p>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={remove.isPending}>Cancel</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            disabled={remove.isPending}
            onClick={(event) => {
              event.preventDefault()
              remove.mutate()
            }}
          >
            {remove.isPending ? "Removing…" : "Remove"}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
