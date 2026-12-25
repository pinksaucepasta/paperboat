"use client"

import Link from "next/link"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { OneLine } from "@/components/one-line"
import { ChoiceField, LongField, optionsOf, TextField } from "@/components/fields"
import { Facts, Panel } from "@/components/page"
import { copyAction, type DialogControl, type RowAction } from "@/components/row-menu"
import { Button } from "@/components/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Skeleton } from "@/components/ui/skeleton"
import { ApiError, operatorAction, useApiQuery, type Data, type Schemas } from "@/lib/api"
import { teamName } from "@/components/links"
import { Label } from "@/components/label"
import { entries } from "@/lib/sign-in-rules"

type Settings = Data<"/v1/admin/settings/sign-in">
type Rules = Settings["rules"]
type Provider = Data<"/v1/admin/settings/sign-in/providers">[number]
type Edit = "join" | "ways" | "addresses"

const registrations = { off: "Only invited people", list: "Only who matches the list", everyone: "Everyone" }
const creators = { admins: "Admins only", everyone: "Everyone" }
const factor = { choice: "Their choice", required: "Required" }
const sessions = { "1": "1 day", "7": "7 days", "30": "30 days" }
const onOff = { on: "On", off: "Off" }
const none = "none"

/** A team by its name; its ID where the first page does not hold it. */
const joined = (teams: Schemas["OperatorTeam"][] | undefined, id: string) => {
  const team = teams?.find((each) => each.id === id)
  return team ? teamName(team) : id
}

/** Who may join this server and how they sign in. Every dialog saves the whole set of rules with its own changes. */
export function SignIn() {
  const settings = useApiQuery<Settings>(["sign-in-rules"], "/v1/admin/settings/sign-in")
  const teams = useApiQuery<Data<"/v1/admin/teams">>(["teams", "for-sign-in"], "/v1/admin/teams?state=active")
  const [editing, setEditing] = useState<Edit>()
  if (settings.isError && !settings.data)
    return <ErrorBlock what="the sign-in rules" error={settings.error} retry={() => settings.refetch()} />
  const data = settings.data
  const rules = data?.rules
  const value = (of: (rules: Rules) => React.ReactNode) =>
    rules ? of(rules) : <Skeleton className="my-0.5 h-4 w-32" />
  const ranges = (list: string[]) => (list.length > 0 ? list.join(", ") : "Everywhere")
  const change = (what: Edit) => (
    <Button size="lg" variant="outline" disabled={!data} onClick={() => setEditing(what)}>
      Change
    </Button>
  )
  const control = { open: true, onOpenChange: () => setEditing(undefined) }
  return (
    <>
      <Panel title="Who may join" action={change("join")}>
        <Facts
          rows={[
            ["Allow registrations", value((r) => registrations[r.registrations])],
            rules?.registrations === "list" && [
              "The list",
              <OneLine key="list">{rules.registration_list.join(", ")}</OneLine>,
            ],
            ["New people join", value((r) => (r.join_team_id ? joined(teams.data?.teams, r.join_team_id) : "No team"))],
            ["Create teams", value((r) => creators[r.team_creation])],
          ]}
        />
      </Panel>
      <Panel title="Signing in" action={change("ways")}>
        <Facts
          rows={[
            ["Password", value((r) => onOff[r.password ? "on" : "off"])],
            ["Second factor", value((r) => (r.second_factor_required ? factor.required : factor.choice))],
            ["Session length", value((r) => sessions[`${r.session_days}`])],
          ]}
        />
      </Panel>
      <Panel title="Allowed addresses" action={change("addresses")}>
        <Facts
          rows={[
            ["People may sign in from", value((r) => <OneLine>{ranges(r.sign_in_ranges)}</OneLine>)],
            ["Admins may come from", value((r) => <OneLine>{ranges(r.admin_ranges)}</OneLine>)],
          ]}
        />
      </Panel>
      <Providers />
      {editing === "join" && data && <JoinDialog {...control} settings={data} teams={teams.data?.teams ?? []} />}
      {editing === "ways" && data && <WaysDialog {...control} settings={data} />}
      {editing === "addresses" && data && <AddressDialog {...control} settings={data} />}
    </>
  )
}

const save = (rules: Rules, h: Parameters<typeof operatorAction>[2], confirmed?: boolean) =>
  operatorAction("PUT", "/v1/admin/settings/sign-in", h, {
    rules,
    ...(confirmed && { everyone_joins_confirmed: true }),
  })

function JoinDialog({
  settings,
  teams,
  ...control
}: { settings: Settings; teams: Schemas["OperatorTeam"][] } & DialogControl) {
  const { rules, mail } = settings
  const [who, setWho] = useState<string>(rules.registrations)
  const [list, setList] = useState(rules.registration_list.join("\n"))
  const [team, setTeam] = useState(rules.join_team_id ?? none)
  const [creation, setCreation] = useState<string>(rules.team_creation)
  // The server refuses "everyone" together with a team until the admin says so.
  const [asked, setAsked] = useState<string>()
  const [confirmed, setConfirmed] = useState(false)
  return (
    <ActionDialog
      {...control}
      title="Who may join"
      target="sign-in"
      submitLabel="Save"
      valid={who !== "list" || entries(list).length > 0}
      run={async (h) => {
        try {
          await save(
            {
              ...rules,
              registrations: who as Rules["registrations"],
              registration_list: entries(list),
              join_team_id: team === none ? undefined : team,
              team_creation: creation as Rules["team_creation"],
            },
            h,
            confirmed,
          )
        } catch (error) {
          if (error instanceof ApiError && error.code === "everyone_joins_team") setAsked(error.message)
          throw error
        }
      }}
    >
      <ChoiceField
        label="Allow registrations"
        value={who}
        onChange={setWho}
        options={optionsOf(registrations)}
        hint={who === "off" ? "An invitation always works." : undefined}
      />
      {who === "list" && (
        <LongField
          label="The list"
          value={list}
          onChange={setList}
          rows={4}
          spellCheck={false}
          hint={
            mail
              ? "One per line: lisa@example.com, *@company.com or 203.0.113.0/24."
              : "Without mail, addresses and domains work only through a sign-in provider."
          }
        />
      )}
      <ChoiceField
        label="New people join"
        value={team}
        onChange={setTeam}
        // shortcut: the first page of teams only; search them here when a server has more than one page.
        options={[
          { value: none, label: "No team" },
          ...teams.map((each) => ({ value: each.id, label: teamName(each) })),
        ]}
        hint={team === none ? undefined : "As a member, once their address is confirmed."}
      />
      <ChoiceField label="Who can create teams" value={creation} onChange={setCreation} options={optionsOf(creators)} />
      {asked && (
        <Label className="flex items-start gap-2 text-sm">
          <Checkbox checked={confirmed} onCheckedChange={(on) => setConfirmed(on === true)} />
          <span>{asked}</span>
        </Label>
      )}
    </ActionDialog>
  )
}

function WaysDialog({ settings, ...control }: { settings: Settings } & DialogControl) {
  const { rules } = settings
  const [password, setPassword] = useState(rules.password ? "on" : "off")
  const [second, setSecond] = useState(rules.second_factor_required ? "required" : "choice")
  const [days, setDays] = useState(`${rules.session_days}`)
  return (
    <ActionDialog
      {...control}
      title="Signing in"
      target="sign-in"
      submitLabel="Save"
      run={(h) =>
        save(
          {
            ...rules,
            password: password === "on",
            second_factor_required: second === "required",
            session_days: Number(days) as Rules["session_days"],
          },
          h,
        )
      }
    >
      <ChoiceField label="Password" value={password} onChange={setPassword} options={optionsOf(onOff)} />
      {rules.password && password === "off" && settings.password_only > 0 && (
        <p className="text-sm">
          {settings.password_only === 1
            ? "1 person has no sign-in provider connected and could not sign in any more."
            : `${settings.password_only} people have no sign-in provider connected and could not sign in any more.`}{" "}
          <Link className="underline underline-offset-4" href="/users?state=password_only">
            Show them
          </Link>
        </p>
      )}
      <ChoiceField
        label="Second factor"
        value={second}
        onChange={setSecond}
        options={optionsOf(factor)}
        hint="Admins always need one."
      />
      <ChoiceField
        label="Session length"
        value={days}
        onChange={setDays}
        options={optionsOf(sessions)}
        hint="Counts from the sign-in. The admin panel always asks again after 8 hours."
      />
    </ActionDialog>
  )
}

function AddressDialog({ settings, ...control }: { settings: Settings } & DialogControl) {
  const { rules, your_address } = settings
  const [people, setPeople] = useState(rules.sign_in_ranges.join("\n"))
  const [admins, setAdmins] = useState(rules.admin_ranges.join("\n"))
  return (
    <ActionDialog
      {...control}
      title="Allowed addresses"
      target="sign-in"
      submitLabel="Save"
      run={(h) => save({ ...rules, sign_in_ranges: entries(people), admin_ranges: entries(admins) }, h)}
    >
      <p className="text-sm text-muted-foreground">
        You are at <span className="font-mono">{your_address}</span>.
      </p>
      <LongField
        label="People may sign in from"
        value={people}
        onChange={setPeople}
        rows={3}
        spellCheck={false}
        hint="One range per line, like 203.0.113.0/24. Empty means everywhere."
      />
      <LongField
        label="Admins may come from"
        value={admins}
        onChange={setAdmins}
        rows={3}
        spellCheck={false}
        hint="Checked on every request to this panel. Empty means everywhere."
      />
    </ActionDialog>
  )
}

/** The callback addresses to enter at the provider: the console's and the admin panel's. */
const callbacks = (provider: Provider) => [provider.callback_url, provider.admin_callback_url]

const providerPath = (id: string) => `/v1/admin/settings/sign-in/providers/${encodeURIComponent(id)}`

function Providers() {
  const providers = useApiQuery<Provider[]>(["sign-in-providers"], "/v1/admin/settings/sign-in/providers")
  const [adding, setAdding] = useState(false)
  return (
    <Panel
      title="Sign-in providers"
      action={
        <Button size="lg" variant="outline" onClick={() => setAdding(true)}>
          Add provider
        </Button>
      }
    >
      {providers.isError && !providers.data ? (
        <ErrorBlock what="the providers" error={providers.error} retry={() => providers.refetch()} />
      ) : (
        <Table
          items={providers.data}
          placeholders={1}
          rowKey={(p) => p.provider_id}
          empty="No sign-in provider."
          columns={[
            {
              header: "Provider",
              className: "w-40",
              cell: (p) => <Name title={p.name} state={{ label: p.on ? "On" : "Off", ok: p.on }} />,
            },
            { header: "Issuer", className: "hidden truncate md:table-cell", cell: (p) => p.issuer },
            {
              header: "New accounts",
              className: "hidden w-32 sm:table-cell",
              cell: (p) => (p.registrations ? "Allowed" : "No"),
            },
          ]}
          actions={(p): RowAction[] => [
            { key: "change", label: "Change", dialog: (c) => <ProviderDialog {...c} provider={p} /> },
            ...callbacks(p).map((url, index) =>
              copyAction(index === 0 ? "callback address" : "admin callback address", url),
            ),
            {
              key: "remove",
              label: "Remove",
              destructive: true,
              dialog: (c) => (
                <ActionDialog
                  {...c}
                  title={`Remove ${p.name}?`}
                  description="Nobody can sign in with it any more."
                  target={p.provider_id}
                  destructive
                  submitLabel="Remove"
                  run={(h) => operatorAction("DELETE", providerPath(p.provider_id), h)}
                />
              ),
            },
          ]}
        />
      )}
      {adding && <ProviderDialog open onOpenChange={setAdding} />}
    </Panel>
  )
}

function ProviderDialog({ provider, ...control }: { provider?: Provider } & DialogControl) {
  const [name, setName] = useState(provider?.name ?? "")
  const [issuer, setIssuer] = useState(provider?.issuer ?? "")
  const [clientId, setClientId] = useState(provider?.client_id ?? "")
  const [secret, setSecret] = useState("")
  const [on, setOn] = useState(provider && !provider.on ? "off" : "on")
  const [newAccounts, setNewAccounts] = useState(provider?.registrations ? "yes" : "no")
  const [trusted, setTrusted] = useState(provider?.trusts_email ? "yes" : "no")
  const yesNo = { yes: "Yes", no: "No" }
  return (
    <ActionDialog<Provider>
      {...control}
      wide
      title={provider ? `Change ${provider.name}` : "Add a sign-in provider"}
      target={provider?.provider_id ?? "sign-in-providers"}
      submitLabel={provider ? "Save" : "Add"}
      valid={
        name.trim() !== "" && issuer.trim() !== "" && clientId.trim() !== "" && (Boolean(provider) || secret !== "")
      }
      run={(h) =>
        operatorAction<Provider>(
          provider ? "PUT" : "POST",
          provider ? providerPath(provider.provider_id) : "/v1/admin/settings/sign-in/providers",
          h,
          {
            name: name.trim(),
            issuer: issuer.trim(),
            client_id: clientId.trim(),
            on: on === "on",
            registrations: newAccounts === "yes",
            trusts_email: trusted === "yes",
            ...(secret && { client_secret: secret }),
          },
        )
      }
      // A new one shows the addresses to enter at the provider.
      secrets={
        provider
          ? undefined
          : (made) =>
              callbacks(made).map((url, index) => ({
                label: index === 0 ? "Callback address" : "Admin callback address",
                value: url,
              }))
      }
    >
      <TextField label="Name" value={name} onChange={setName} maxLength={60} autoComplete="off" />
      <TextField label="Issuer address" type="url" value={issuer} onChange={setIssuer} autoComplete="off" />
      <TextField label="Client ID" value={clientId} onChange={setClientId} autoComplete="off" />
      <TextField
        label="Client secret"
        type="password"
        value={secret}
        onChange={setSecret}
        autoComplete="new-password"
        hint={provider ? "Empty keeps the saved one." : undefined}
      />
      <ChoiceField label="State" value={on} onChange={setOn} options={optionsOf(onOff)} />
      <ChoiceField
        label="May make new accounts"
        value={newAccounts}
        onChange={setNewAccounts}
        options={optionsOf(yesNo)}
      />
      <ChoiceField
        label="Trust its email addresses"
        value={trusted}
        onChange={setTrusted}
        options={optionsOf(yesNo)}
        hint="Yes joins it to an account with the same email at once."
      />
    </ActionDialog>
  )
}
