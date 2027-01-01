"use client"

import { useState } from "react"
import { ChoiceField, optionsOf } from "@/components/fields"
import { RecordLink, teamHref, teamName, userHref } from "@/components/links"
import { SearchField } from "@/components/list-toolbar"
import { Button } from "@/components/button"
import { TextButton } from "@/components/text-button"
import { useDebounced } from "@/hooks/use-debounced"
import { useApiQuery, useFeature, type Data, type Schemas } from "@/lib/api"
import { planName } from "@/lib/customers"

export type Audience = { kind: string; value: string }

const names: Record<string, string> = {
  all: "Everyone",
  paid: "Paying customers",
  plan: "People on a plan",
  team: "One team",
  user: "One user",
}
const picked = (kind: string) => kind === "team" || kind === "user"
export const audienceReady = ({ kind, value }: Audience) => kind === "all" || kind === "paid" || value !== ""

/** Who got it, as a list says it. */
export function AudienceName({ kind, value }: Audience) {
  if (picked(kind) && value)
    return <RecordLink href={kind === "team" ? teamHref(value) : userHref(value)}>{names[kind]}</RecordLink>
  return kind === "plan" ? `${planName(value === "free" ? "" : value)} plan` : names[kind]
}

/** Who gets it: everyone, a plan, or one team or user found by search. */
export function AudienceField({
  audience,
  onChange,
  paid,
}: {
  audience: Audience
  onChange: (audience: Audience) => void
  /** Also offers "Paying customers". */ paid?: boolean
}) {
  const { kind, value } = audience
  const { all, paid: paying, plan, ...rest } = names
  const sells = useFeature("billing")
  return (
    <>
      <ChoiceField
        label="Who gets it"
        value={kind}
        onChange={(next) => onChange({ kind: next, value: "" })}
        options={optionsOf({ all, ...(sells && { ...(paid && { paid: paying }), plan }), ...rest })}
      />
      {kind === "plan" && (
        <ChoiceField
          label="Plan"
          value={value}
          onChange={(next) => onChange({ kind, value: next })}
          options={[
            ...(value ? [] : [{ value: "", label: "Pick a plan", disabled: true }]),
            ...optionsOf({ free: "Free", pro: "Pro", team: "Team" }),
          ]}
        />
      )}
      {picked(kind) && (
        <PersonField key={kind} kind={kind} value={value} onChange={(next) => onChange({ kind, value: next })} />
      )}
    </>
  )
}

type Person = { id: string; name: string; below?: string }
const ofTeam = (t: Schemas["OperatorTeam"]): Person => ({
  id: t.id,
  name: teamName(t),
  below: `owned by ${t.owner.email}`,
})
const ofUser = (a: Schemas["OperatorAccount"]): Person => ({
  id: a.id,
  name: a.display_name || a.primary_email,
  below: a.display_name ? a.primary_email : undefined,
})

function PersonField({ kind, value, onChange }: { kind: string; value: string; onChange: (id: string) => void }) {
  const team = kind === "team"
  const [typed, setTyped] = useState("")
  const q = useDebounced(typed.trim(), 300)
  const path = team ? "/v1/admin/teams" : "/v1/admin/accounts"
  const found = useApiQuery<Data<"/v1/admin/teams"> | Data<"/v1/admin/accounts">>(
    ["audience", kind, q],
    value ? null : `${path}?${q && `q=${encodeURIComponent(q)}&`}limit=3`,
  )
  const one = useApiQuery<Schemas["OperatorTeam"] & Schemas["OperatorAccount"]>(
    ["audience", kind, "one", value],
    value ? `${path}/${encodeURIComponent(value)}` : null,
  )
  const people = (found.data?.items ?? []).map((item) =>
    team ? ofTeam(item as Schemas["OperatorTeam"]) : ofUser(item as Schemas["OperatorAccount"]),
  )
  if (value) {
    const person = one.data && (team ? ofTeam(one.data) : ofUser(one.data))
    return (
      <div
        className="flex items-center justify-between gap-3 rounded-md bg-surface py-1.5 pr-1.5 pl-3 text-sm"
        data-audience-chosen
      >
        <span className="min-w-0 truncate">
          {person
            ? [person.name, person.below].filter(Boolean).join(", ")
            : one.isError
              ? "Couldn’t load who it is"
              : "Loading…"}
        </span>
        <TextButton type="button" onClick={() => onChange("")}>
          Change
        </TextButton>
      </div>
    )
  }
  return (
    <div className="flex flex-col gap-1.5">
      <SearchField
        wide
        value={typed}
        onChange={setTyped}
        placeholder={team ? "Search teams by name or owner" : "Search users by name or email"}
      />
      <ul className="flex flex-col text-sm" aria-label="Matches">
        {people.map((p) => (
          <li key={p.id}>
            <button
              type="button"
              className="flex w-full items-baseline gap-2 rounded-md px-3 py-1.5 text-left outline-none hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring/30"
              onClick={() => onChange(p.id)}
            >
              <span className="min-w-0 truncate">{p.name}</span>
              {p.below && <span className="min-w-0 truncate text-xs text-muted-foreground">{p.below}</span>}
            </button>
          </li>
        ))}
        {people.length === 0 && (
          <li className="px-3 py-1.5 text-muted-foreground">
            {found.isPending ? "Searching…" : found.isError ? "Couldn’t search. Try again." : "No match."}
          </li>
        )}
      </ul>
    </div>
  )
}
