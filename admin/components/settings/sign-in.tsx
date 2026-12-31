"use client"

import { useAllPages } from "@/lib/paging"
import { PlusIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { CommandBlock } from "@/components/command-block"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { OneLine } from "@/components/one-line"
import { ChoiceField, FieldName, LongField, optionsOf, TextField } from "@/components/fields"
import { Facts, Panel } from "@/components/page"
import { copyAction, type DialogControl, type RowAction } from "@/components/row-menu"
import { Button } from "@/components/button"
import { Choice } from "@/components/choice"
import { SettingRow } from "@/components/section"
import { Switch } from "@/components/switch"
import { Checkbox } from "@/components/ui/checkbox"
import { Field } from "@/components/ui/field"
import { Skeleton } from "@/components/ui/skeleton"
import { ApiError, operatorAction, useApiQuery, type Data, type Schemas } from "@/lib/api"
import { teamName } from "@/components/links"
import { Label } from "@/components/label"
import { entries } from "@/lib/sign-in-rules"
import { useCount } from "@/lib/last-count"
import { useSave } from "@/lib/use-save"
import { TextSkeleton } from "@/components/skeletons"

type Settings = Data<"/v1/admin/settings/sign-in">
type Rules = Settings["rules"]
type ProviderList = Data<"/v1/admin/settings/sign-in/providers">
type Provider = ProviderList["items"][number]
type NextProvider = ProviderList["next"]
type Edit = "join" | "addresses"

const registrations = {
  off: "Only people you invite",
  list: "People you invite, and emails or IP ranges you list",
  everyone: "Everyone",
}
const creators = { admins: "Admins only", everyone: "Everyone" }
const sessions = { "1": "1 day", "7": "7 days", "30": "30 days" }
const approvals = { admin: "An admin approves them", auto: "Automatic" }
const onOff = { on: "On", off: "Off" }
const none = "none"

/** A team by its name; its ID where the first page does not hold it. */
const joined = (teams: Schemas["OperatorTeam"][] | undefined, id: string) => {
  const team = teams?.find((each) => each.id === id)
  return team ? teamName(team) : id
}

/** Who may join this server and how they sign in. Every change saves the whole set of rules. */
export function SignIn() {
  const settings = useApiQuery<Settings>(["sign-in-rules"], "/v1/admin/settings/sign-in")
  const teams = useAllPages<Schemas["OperatorTeam"]>("/v1/admin/teams?state=active")
  const [editing, setEditing] = useState<Edit>()
  const data = settings.data
  const rules = data?.rules
  const listed = useCount("listed", rules && Number(rules.registrations === "list")) > 0
  if (settings.isError && !data)
    return <ErrorBlock what="the sign-in rules" error={settings.error} retry={() => settings.refetch()} />
  const value = (of: (rules: Rules) => React.ReactNode) => (rules ? of(rules) : <TextSkeleton className="w-32" />)
  const ranges = (list: string[]) => (list.length > 0 ? list.join(", ") : "Everywhere")
  const change = (what: Edit) => (
    <Button size="lg" variant="outline" disabled={!data} onClick={() => setEditing(what)}>
      Change
    </Button>
  )
  const control = { open: true, onOpenChange: () => setEditing(undefined) }
  return (
    <>
      <Panel
        title="Who may join"
        info="Invite people one by one, or allow emails: one address, or everyone of a company with *@company.com. The email must be confirmed."
        action={change("join")}
      >
        <Facts
          rows={[
            ["New accounts", value((r) => registrations[r.registrations])],
            listed && [
              "Allowed emails and IP ranges",
              value((r) => <OneLine>{r.registration_list.join(", ")}</OneLine>),
            ],
            ["Approval", value((r) => approvals[r.automatic_approval ? "auto" : "admin"])],
            ["New people join", value((r) => (r.join_team_id ? joined(teams.data, r.join_team_id) : "No team"))],
            ["Create teams", value((r) => creators[r.team_creation])],
          ]}
        />
      </Panel>
      <Ways settings={data} />
      <Providers />
      <Panel title="Allowed IP addresses" action={change("addresses")}>
        <Facts
          rows={[
            ["People may sign in from", value((r) => <OneLine>{ranges(r.sign_in_ranges)}</OneLine>)],
            ["Admins may come from", value((r) => <OneLine>{ranges(r.admin_ranges)}</OneLine>)],
          ]}
        />
      </Panel>
      {editing === "join" && data && <JoinDialog {...control} settings={data} teams={teams.data ?? []} />}
      {editing === "addresses" && data && <AddressDialog {...control} settings={data} />}
    </>
  )
}

const saveRules = (
  rules: Rules,
  h: Parameters<typeof operatorAction>[2],
  { confirmed, approveWaiting }: { confirmed?: boolean; approveWaiting?: boolean } = {},
) =>
  operatorAction("PUT", "/v1/admin/settings/sign-in", h, {
    rules,
    ...(confirmed && { everyone_joins_confirmed: true }),
    ...(approveWaiting && { approve_waiting: true }),
  })

function JoinDialog({
  settings,
  teams,
  ...control
}: { settings: Settings; teams: Schemas["OperatorTeam"][] } & DialogControl) {
  const { rules, mail, waiting } = settings
  const [who, setWho] = useState<string>(rules.registrations)
  const [list, setList] = useState(rules.registration_list.join("\n"))
  const [team, setTeam] = useState(rules.join_team_id ?? none)
  const [creation, setCreation] = useState<string>(rules.team_creation)
  const [approval, setApproval] = useState(rules.automatic_approval ? "auto" : "admin")
  const [approveWaiting, setApproveWaiting] = useState(false)
  // The server refuses "everyone" together with a team until the admin says so.
  const [asked, setAsked] = useState<string>()
  const [confirmed, setConfirmed] = useState(false)
  return (
    <ActionDialog
      {...control}
      title="Who may join"
      target="sign-in"
      submitLabel="Save"
      pendingLabel="Saving…"
      valid={who !== "list" || entries(list).length > 0}
      run={async (h) => {
        try {
          await saveRules(
            {
              ...rules,
              registrations: who as Rules["registrations"],
              registration_list: entries(list),
              automatic_approval: approval === "auto",
              join_team_id: team === none ? undefined : team,
              team_creation: creation as Rules["team_creation"],
            },
            h,
            { confirmed, approveWaiting: approval === "auto" && approveWaiting },
          )
        } catch (error) {
          if (error instanceof ApiError && error.code === "everyone_joins_team") setAsked(error.message)
          throw error
        }
      }}
    >
      <ChoiceField
        label="New accounts"
        value={who}
        onChange={setWho}
        options={optionsOf(registrations)}
        hint={who === "everyone" ? "Anyone who opens the console can make one." : undefined}
      />
      {who === "list" && (
        <LongField
          label="Allowed emails and IP ranges"
          value={list}
          onChange={setList}
          rows={4}
          spellCheck={false}
          hint={
            mail
              ? "One per line: lisa@example.com, or *@company.com for everyone there. The email must be confirmed. An IP range works too."
              : "One per line: lisa@example.com or *@company.com. Without a mail server nobody can confirm an email, so these work only through a sign-in provider."
          }
        />
      )}
      <ChoiceField
        label="Approval"
        value={approval}
        onChange={setApproval}
        options={optionsOf(approvals)}
        hint={approval === "admin" ? "Until then they can’t sign in. People you invite don’t wait." : undefined}
      />
      {approval === "auto" && waiting > 0 && (
        <Label className="flex items-start gap-2 text-sm">
          <Checkbox checked={approveWaiting} onCheckedChange={(on) => setApproveWaiting(on === true)} />
          <span>
            {waiting === 1
              ? "Also approve the 1 person who waits now"
              : `Also approve the ${waiting} people who wait now`}
          </span>
        </Label>
      )}
      <ChoiceField
        label="New people join"
        value={team}
        onChange={setTeam}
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

/** The ways to sign in, each changed in its row. */
function Ways({ settings }: { settings?: Settings }) {
  const providers = useProviders()
  const { save, shown } = useSave<{ rules: Rules }>("/v1/admin/settings/sign-in", "sign-in", ["sign-in-rules"])
  const [asking, setAsking] = useState(false)
  const rules = shown?.rules ?? settings?.rules
  const set = (change: Partial<Rules>) => rules && save({ rules: { ...rules, ...change } })
  const other = useCount("providers", providers.data && Number(providers.data.items.some((p) => p.on))) > 0
  return (
    <Panel title="Signing in">
      <div className="border-t border-divider">
        <SettingRow
          label="Sign in with a password"
          description={
            other
              ? "When off, people sign in only with a sign-in provider below."
              : "The only way in until you add a sign-in provider below."
          }
          htmlFor="password"
        >
          <Switch
            id="password"
            aria-label="Sign in with a password"
            checked={rules?.password ?? true}
            disabled={!rules || (rules.password && !other)}
            onCheckedChange={(on) => (on ? set({ password: true }) : setAsking(true))}
          />
        </SettingRow>
        <SettingRow
          label="Second factor for everyone"
          description="When off, everyone decides for themselves. Whoever opens this panel always needs one."
          htmlFor="second-factor"
        >
          <Switch
            id="second-factor"
            aria-label="Second factor for everyone"
            checked={rules?.second_factor_required ?? false}
            disabled={!rules}
            onCheckedChange={(on) => set({ second_factor_required: on })}
          />
        </SettingRow>
        <SettingRow
          label="Stay signed in for"
          description="Counts from the sign-in. This panel asks again after 8 hours."
        >
          {rules ? (
            <Choice
              name="session-length"
              title="Stay signed in for"
              value={`${rules.session_days}`}
              options={optionsOf(sessions)}
              onChange={(days) => set({ session_days: Number(days) as Rules["session_days"] })}
            />
          ) : (
            <Skeleton className="h-8 w-24" />
          )}
        </SettingRow>
      </div>
      {rules && settings && (
        <ActionDialog
          open={asking}
          onOpenChange={setAsking}
          title="Turn passwords off?"
          description="People then sign in only with a sign-in provider. You can turn passwords on again."
          target="sign-in"
          submitLabel="Turn off"
          pendingLabel="Turning off…"
          run={(h) => saveRules({ ...rules, password: false }, h)}
        >
          {settings.password_only > 0 && (
            <p className="text-sm">
              {settings.password_only === 1
                ? "1 person has no sign-in provider connected and could not sign in any more."
                : `${settings.password_only} people have no sign-in provider connected and could not sign in any more.`}{" "}
              <Link className="underline underline-offset-4" href="/users?state=password_only">
                Show them
              </Link>
            </p>
          )}
        </ActionDialog>
      )}
    </Panel>
  )
}

function AddressDialog({ settings, ...control }: { settings: Settings } & DialogControl) {
  const { rules, your_address } = settings
  const [people, setPeople] = useState(rules.sign_in_ranges.join("\n"))
  const [admins, setAdmins] = useState(rules.admin_ranges.join("\n"))
  return (
    <ActionDialog
      {...control}
      title="Allowed IP addresses"
      target="sign-in"
      submitLabel="Save"
      pendingLabel="Saving…"
      run={(h) => saveRules({ ...rules, sign_in_ranges: entries(people), admin_ranges: entries(admins) }, h)}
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

const useProviders = () => useApiQuery<ProviderList>(["sign-in-providers"], "/v1/admin/settings/sign-in/providers")

function Providers() {
  const providers = useProviders()
  const [adding, setAdding] = useState<NextProvider>()
  // Asked again each time: another admin may have used the address this page got earlier.
  const add = async () => setAdding((await providers.refetch()).data?.next)
  return (
    <Panel
      title="Sign-in providers"
      action={
        <Button size="lg" disabled={!providers.data?.next || providers.isFetching} onClick={add}>
          <PlusIcon data-icon="inline-start" />
          Add provider
        </Button>
      }
    >
      {providers.isError && !providers.data ? (
        <ErrorBlock what="the providers" error={providers.error} retry={() => providers.refetch()} />
      ) : (
        <Table
          items={providers.data?.items}
          placeholders={1}
          rowKey={(p) => p.provider_id}
          empty="No sign-in provider."
          columns={[
            {
              header: "Provider",
              className: "w-40 xl:w-[16%]",
              cell: (p) => <Name title={p.name} state={{ label: p.on ? "On" : "Off", ok: p.on }} />,
            },
            { header: "Issuer", className: "hidden truncate md:table-cell", cell: (p) => p.issuer },
            {
              header: "New accounts",
              className: "hidden w-32 sm:table-cell xl:w-[13%]",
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
                  pendingLabel="Removing…"
                  run={(h) => operatorAction("DELETE", providerPath(p.provider_id), h)}
                />
              ),
            },
          ]}
        />
      )}
      {adding && <ProviderDialog open onOpenChange={(open) => !open && setAdding(undefined)} next={adding} />}
    </Panel>
  )
}

function ProviderDialog({ provider, next, ...control }: { provider?: Provider; next?: NextProvider } & DialogControl) {
  const [name, setName] = useState(provider?.name ?? "")
  const [issuer, setIssuer] = useState(provider?.issuer ?? "")
  const [clientId, setClientId] = useState(provider?.client_id ?? "")
  const [secret, setSecret] = useState("")
  const [on, setOn] = useState(provider && !provider.on ? "off" : "on")
  const [newAccounts, setNewAccounts] = useState(provider?.registrations ? "yes" : "no")
  const [trusted, setTrusted] = useState(provider?.trusts_email ? "yes" : "no")
  const yesNo = { yes: "Yes", no: "No" }
  const addresses = provider ?? next
  return (
    <ActionDialog<Provider>
      {...control}
      wide
      title={provider ? `Change ${provider.name}` : "Add a sign-in provider"}
      target={provider?.provider_id ?? "sign-in-providers"}
      submitLabel={provider ? "Save" : "Add"}
      pendingLabel={provider ? "Saving…" : "Adding…"}
      valid={
        name.trim() !== "" && issuer.trim() !== "" && clientId.trim() !== "" && (Boolean(provider) || secret !== "")
      }
      run={(h) =>
        operatorAction<Provider>(
          provider ? "PUT" : "POST",
          provider ? providerPath(provider.provider_id) : "/v1/admin/settings/sign-in/providers",
          h,
          {
            ...(next && { provider_id: next.provider_id }),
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
    >
      {addresses && (
        <div className="flex flex-col gap-3 border-b border-divider pb-4" data-provider-callbacks>
          {(
            [
              ["Callback address", addresses.callback_url, "Copy callback address"],
              ["Admin callback address", addresses.admin_callback_url, "Copy admin callback address"],
              ["Sign-out address", addresses.sign_out_url, "Copy sign-out address"],
            ] as const
          ).map(([label, url, copyLabel]) => (
            <Field key={label} className="gap-1.5">
              <FieldName>{label}</FieldName>
              <CommandBlock command={url} label={copyLabel} />
            </Field>
          ))}
        </div>
      )}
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
