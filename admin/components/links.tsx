"use client"

import Link from "next/link"
import { useCan, type Schemas } from "@/lib/api"

export const userHref = (id: string) => `/users/${encodeURIComponent(id)}`
export const teamHref = (id: string) => `/teams/${encodeURIComponent(id)}`
export const machineHref = (id: string) => `/machines/${encodeURIComponent(id)}`
export const errorHref = (reference: string) => `/errors/${encodeURIComponent(reference)}`
export const trackerHref = (project: string, issue: string) =>
  `/errors/tracker/${encodeURIComponent(project)}/${encodeURIComponent(issue)}`
export const regionHref = (id: string) => `/regions/${encodeURIComponent(id)}`

/** Whose plan it is: `personal:<account>` or `team:<team>`. */
export function workspaceHref(id: string): string {
  const owner = id.slice(id.indexOf(":") + 1)
  return id.startsWith("team:") ? teamHref(owner) : userHref(owner)
}

/** A link inside a list's row or a line of facts; it stays above the row's own link. */
export function RecordLink({ href, children }: { href: string; children: React.ReactNode }) {
  return (
    <Link
      href={href}
      className="relative z-10 rounded-sm underline-offset-4 outline-none hover:text-foreground hover:underline focus-visible:ring-2 focus-visible:ring-ring/30"
    >
      {children}
    </Link>
  )
}

type Person = Schemas["OperatorPerson"]

/** What an operator is called; the e-mail until they say their name. */
export const operatorName = (o: { name: string; email: string }) => o.name || o.email

export const personName = (person: Person) => person.name || person.email || "Deleted user"

/** Whose something is: the team when it belongs to one, else the person. Plain text for a role that may not open customers. */
export function Owner({
  person,
  team,
  withEmail,
}: {
  person: Person
  team?: { id?: string; name?: string }
  withEmail?: boolean
}) {
  const people = useCan("people")
  const name = team?.id ? team.name || team.id : personName(person)
  const email = !team?.id && withEmail && person.name && person.email ? person.email : ""
  const title = !team?.id && person.name && person.email ? `${person.name} (${person.email})` : name
  if (!people || (!team?.id && !person.id))
    return (
      <span className="truncate" title={title}>
        {name}
        {email && <span className="text-muted-foreground"> ({email})</span>}
      </span>
    )
  return (
    <span className="truncate" title={title}>
      <RecordLink href={team?.id ? teamHref(team.id) : userHref(person.id)}>{name}</RecordLink>
      {email && <span className="text-muted-foreground"> ({email})</span>}
    </span>
  )
}

/** A team without a name of its own is called by its ID, as in the console. */
export const teamName = (team: Pick<Schemas["OperatorTeam"], "name" | "id">) => team.name || team.id
