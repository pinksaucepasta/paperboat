"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useRouter } from "next/navigation"
import { useId } from "react"
import { clientConfigQuery, useApiQuery, useMachines, useWorkspace } from "@/lib/api"
import {
  actionLabels,
  createApiToken,
  machineActions,
  myAccessQuery,
  namePattern,
  PolicyError,
  policyHidden,
  policyQuery,
  reachableMachines,
  tagsQuery,
} from "@/lib/policy"
import { queryKeys } from "@/lib/query-keys"
import { apiTokensPage } from "@/lib/sections"
import {
  dateInDays,
  daysUntil,
  expiryChoices,
  permissionDetails,
  tokenAreas,
  tokenLimits,
  type AreaPermissions,
} from "@/lib/token-scope"
import { useNow } from "@/lib/use-now"
import { useTimeFormat } from "@/lib/use-time-format"
import { TokenMachines } from "@/components/access/token-machines"
import { CommandBlock } from "@/components/command-block"
import { NativeSelect } from "@/components/native-select"
import { OneTimeSecret } from "@/components/one-time-secret"
import { SectionHeading } from "@/components/section"
import { Button } from "@/components/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

type Mode = "full" | "limited"
type Form = {
  name: string
  expiry: string
  customDate: string
  /** Not chosen for the user: what a token may do is the one thing to decide here. */
  mode: Mode | null
  machines: "all" | "selected"
  targets: string[]
  actions: string[]
  permissions: AreaPermissions
}

/** Create token: one form, then the token, once. */
export function NewToken() {
  const [form, setForm] = useShellState<Form>("access/new-token.tsx:form", {
    name: "",
    expiry: "90",
    customDate: "",
    mode: null,
    machines: "all",
    targets: [],
    actions: [],
    permissions: {},
  })
  // Problems show once Create token was pressed, not while the form is still being filled in.
  const [tried, setTried] = useShellState("access/new-token.tsx:tried", false)
  const time = useTimeFormat()
  const workspace = useWorkspace()
  const queryClient = useQueryClient()
  const now = useNow(60_000)
  const days = form.expiry === "custom" ? (form.customDate ? daysUntil(form.customDate, now) : 0) : Number(form.expiry)
  const create = useMutation({
    mutationFn: () =>
      createApiToken(workspace?.id ?? "", {
        name: form.name,
        expires_in_days: days,
        ...(form.mode === "limited"
          ? tokenLimits(form.machines === "all" ? "all" : form.targets, form.actions, form.permissions)
          : {}),
      }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: queryKeys.apiTokens(workspace?.id ?? "") }),
  })
  const change = (next: Partial<Form>) => {
    if (create.isError) create.reset()
    setForm({ ...form, ...next })
  }

  if (create.isSuccess) return <Created name={form.name} secret={create.data.secret} />

  const nameProblem = !form.name ? "Name the token." : namePattern.test(form.name) ? undefined : nameHint
  const expiryProblem = days > 0 ? undefined : "Choose a date."
  const modeProblem = form.mode ? undefined : "Choose what the token can do."
  const limited = form.mode === "limited"
  // Which machines matters only for the machine actions.
  const machinesProblem =
    limited && form.actions.length && form.machines === "selected" && !form.targets.length
      ? "Choose at least one machine or tag."
      : undefined
  const actionsProblem =
    limited && !form.actions.length && !Object.keys(form.permissions).length ? "Allow at least one thing." : undefined
  const valid = !(nameProblem || expiryProblem || modeProblem || machinesProblem || actionsProblem)
  const problems = create.error instanceof PolicyError ? (create.error.details.errors ?? []) : []
  const expires = now > 0 && days > 0 ? new Date(now + days * 86_400_000) : null

  return (
    <form
      className="flex flex-col gap-8"
      noValidate
      onSubmit={(event) => {
        event.preventDefault()
        setTried(true)
        if (valid) return create.mutate()
        const root = event.currentTarget
        // After the problems render: go to the first one.
        requestAnimationFrame(() => {
          const first = root.querySelector<HTMLElement>("[data-problem]")
          first?.scrollIntoView({ block: "center" })
          first?.querySelector<HTMLElement>("input, select, button")?.focus({ preventScroll: true })
        })
      }}
    >
      <div className="grid gap-6 sm:grid-cols-2">
        <Field className="gap-1.5" data-problem={tried && nameProblem ? "" : undefined}>
          <FieldLabel htmlFor="token-name">Name</FieldLabel>
          <Input
            id="token-name"
            autoFocus
            placeholder="ci-runner"
            value={form.name}
            onChange={(event) => change({ name: event.target.value.toLowerCase() })}
            aria-invalid={Boolean(tried && nameProblem)}
            autoComplete="off"
            spellCheck={false}
          />
          {tried && nameProblem ? (
            <FieldError>{nameProblem}</FieldError>
          ) : (
            <span className="text-xs text-muted-foreground">{nameHint}</span>
          )}
        </Field>
        <Field className="gap-1.5" data-problem={tried && expiryProblem ? "" : undefined}>
          <FieldLabel htmlFor="token-expiry">Expires after</FieldLabel>
          <div className="flex gap-2">
            <NativeSelect
              id="token-expiry"
              className="min-w-32 flex-1"
              value={form.expiry}
              onChange={(event) => change({ expiry: event.target.value })}
            >
              {expiryChoices.map((choice) => (
                <option key={choice.id} value={choice.id}>
                  {choice.label}
                </option>
              ))}
            </NativeSelect>
            {form.expiry === "custom" && (
              <Input
                type="date"
                aria-label="Expiration date"
                className="w-40"
                min={now > 0 ? dateInDays(1, now) : undefined}
                max={now > 0 ? dateInDays(365, now) : undefined}
                value={form.customDate}
                onChange={(event) => change({ customDate: event.target.value })}
              />
            )}
          </div>
          {tried && expiryProblem ? (
            <FieldError>{expiryProblem}</FieldError>
          ) : (
            <span className="min-h-4 text-xs text-muted-foreground">
              {expires && `Stops working on ${time.date(expires.toISOString(), "date")}`}
            </span>
          )}
        </Field>
      </div>
      <Block title="Access" problem={tried ? modeProblem : undefined}>
        <ModeChoice value={form.mode} onChange={(mode) => change({ mode })} />
        <p className="text-xs text-muted-foreground">
          A token never does more than you may do at that moment. No token can buy, change sign-in settings, make
          tokens, make or change recipes, or delete or give away a team.
        </p>
      </Block>
      {limited && (
        <>
          <Block title="Areas" problem={tried ? actionsProblem : undefined}>
            <AreaTable permissions={form.permissions} onChange={(permissions) => change({ permissions })} />
          </Block>
          <MachinesBlock form={form} onChange={change} problem={tried ? machinesProblem : undefined} />
          <Block title="On machines">
            <PermissionList actions={form.actions} onChange={(actions) => change({ actions })} />
          </Block>
        </>
      )}
      {create.isError && (
        <div className="flex flex-col gap-1 text-sm text-destructive">
          <p>
            <ErrorMessage error={create.error} />
          </p>
          {problems.map((problem, index) => (
            <p key={index}>
              <span className="font-mono text-xs">{problem.path}</span> {problem.message}
            </p>
          ))}
        </div>
      )}
      <div className="flex gap-2">
        <Button
          variant="outline"
          size="lg"
          type="button"
          disabled={create.isPending}
          nativeButton={false}
          render={<Link href={apiTokensPage.href} />}
        >
          Cancel
        </Button>
        <Button size="lg" type="submit" disabled={create.isPending || !workspace}>
          {create.isPending ? "Creating…" : "Create token"}
        </Button>
      </div>
    </form>
  )
}

const nameHint = "Lowercase letters, numbers, dots, dashes and underscores. Up to 63."

/** A part of the form under its title, with what is wrong with it. */
function Block({
  title,
  id,
  problem,
  children,
}: {
  title: string
  id?: string
  problem?: string
  children: React.ReactNode
}) {
  return (
    <section className="flex flex-col gap-2" data-problem={problem ? "" : undefined}>
      <h2 id={id} className="text-sm font-medium">
        {title}
      </h2>
      {children}
      {problem && <FieldError>{problem}</FieldError>}
    </section>
  )
}

const modes = [
  { mode: "full", title: "Full access", detail: "Everything you can do in this workspace." },
  { mode: "limited", title: "Limited", detail: "Sees and uses only what you choose." },
] as const

function ModeChoice({ value, onChange }: { value: Mode | null; onChange: (mode: Mode) => void }) {
  return (
    <div role="radiogroup" aria-label="Access" className="grid gap-2 sm:grid-cols-2">
      {modes.map(({ mode, title, detail }) => (
        <label
          key={mode}
          className="flex cursor-pointer items-start gap-3 surface rounded-lg p-4 text-sm transition-colors hover:bg-accent has-checked:bg-accent has-focus-visible:ring-2 has-focus-visible:ring-ring/30"
        >
          <input
            type="radio"
            name="token-access"
            className="mt-0.5 size-4 shrink-0 accent-primary outline-none"
            checked={value === mode}
            onChange={() => onChange(mode)}
          />
          <span className="flex flex-col gap-0.5">
            <span className="font-medium">{title}</span>
            <span className="text-muted-foreground">{detail}</span>
          </span>
        </label>
      ))}
    </div>
  )
}

function MachinesBlock({
  form,
  problem,
  onChange,
}: {
  form: Form
  problem?: string
  onChange: (next: Partial<Form>) => void
}) {
  const workspace = useWorkspace()
  const labelId = useId()
  const policy = useApiQuery(policyQuery(workspace?.id ?? ""))
  const machines = useMachines()
  // A member who may not see the policy picks from the tags and machines they reach.
  const hidden = policyHidden(policy.error)
  const mine = useApiQuery({ ...myAccessQuery(workspace?.id ?? ""), enabled: hidden })
  const myTags = useApiQuery({ ...tagsQuery(workspace?.id ?? ""), enabled: hidden })
  const names = hidden ? reachableMachines(mine.data ?? []) : (policy.data?.names.machines ?? [])
  const tags = hidden ? (myTags.data?.tags.map((tag) => tag.name) ?? []) : (policy.data?.names.tags ?? [])
  const none = !machines.isPending && !policy.isPending && machines.data?.length === 0 && tags.length === 0
  const choices = [
    { id: "all" as const, label: "All machines", disabled: false },
    { id: "selected" as const, label: none ? "Only selected (no machines yet)" : "Only selected", disabled: none },
  ]
  return (
    <Block title="Machines" id={labelId} problem={problem}>
      <div role="radiogroup" aria-label="Machines" className="flex flex-col gap-2 text-sm">
        {choices.map((choice) => (
          <label
            key={choice.id}
            className={`flex items-center gap-3 ${choice.disabled ? "text-muted-foreground" : "cursor-pointer"}`}
          >
            <input
              type="radio"
              name="token-machines"
              className="size-4 accent-primary"
              checked={form.machines === choice.id}
              disabled={choice.disabled}
              onChange={() => onChange({ machines: choice.id })}
            />
            {choice.label}
          </label>
        ))}
      </div>
      {form.machines === "selected" && (
        <div className="pl-7">
          <TokenMachines
            labelledBy={labelId}
            tags={tags}
            names={names}
            value={form.targets}
            onChange={(targets) => onChange({ targets })}
          />
        </div>
      )}
    </Block>
  )
}

const areaNotes: Partial<Record<keyof AreaPermissions, string>> = {
  recipes: "Revokes recipes. Making or changing one needs you to sign in.",
  access_policy: "Can widen what your other tokens and other people reach.",
  members: "Can change what other people may do, and with that what their tokens reach.",
}

/** Each area of the workspace: closed, read, or change (which includes read). */
function AreaTable({
  permissions,
  onChange,
}: {
  permissions: AreaPermissions
  onChange: (permissions: AreaPermissions) => void
}) {
  return (
    <div className="grid border-t border-divider lg:grid-cols-2 lg:gap-x-8">
      {tokenAreas.map(({ id, title, readOnly }) => (
        <div key={id} className="flex flex-col justify-center gap-1 border-b border-divider py-2 text-sm">
          <div className="flex min-h-8 items-center justify-between gap-3">
            <span className="min-w-0 font-medium">{title}</span>
            <ToggleGroup
              aria-label={title}
              value={[permissions[id] ?? "none"]}
              onValueChange={(next) => {
                if (!next[0]) return
                const rest = { ...permissions }
                delete rest[id]
                onChange(next[0] === "none" ? rest : { ...rest, [id]: next[0] })
              }}
              variant="segmented"
              className="w-48 shrink-0"
            >
              <ToggleGroupItem value="none">None</ToggleGroupItem>
              <ToggleGroupItem value="read">Read</ToggleGroupItem>
              {!readOnly && <ToggleGroupItem value="change">Change</ToggleGroupItem>}
            </ToggleGroup>
          </div>
          {permissions[id] === "change" && areaNotes[id] && (
            <span className="text-xs text-muted-foreground">{areaNotes[id]}</span>
          )}
        </div>
      ))}
    </div>
  )
}

/** What the token may do, one checkbox each: a click anywhere on the row turns it on. */
function PermissionList({ actions, onChange }: { actions: string[]; onChange: (actions: string[]) => void }) {
  const all = actions.length === machineActions.length
  const row = "flex min-h-12 cursor-pointer items-center gap-3 border-b border-divider py-2 text-sm hover:bg-surface"
  return (
    <div className="grid border-t border-divider lg:grid-cols-2 lg:gap-x-8">
      <label className={`${row} lg:col-span-2`}>
        <Checkbox
          checked={all}
          indeterminate={actions.length > 0 && !all}
          onCheckedChange={(on) => onChange(on ? [...machineActions] : [])}
        />
        <span className="font-medium">Select all</span>
      </label>
      {machineActions.map((action) => (
        <label key={action} className={row}>
          <Checkbox
            aria-label={actionLabels[action]}
            checked={actions.includes(action)}
            onCheckedChange={(on) => onChange(on ? [...actions, action] : actions.filter((entry) => entry !== action))}
          />
          <span className="flex min-w-0 flex-col">
            <span className="font-medium">{actionLabels[action]}</span>
            <span className="text-muted-foreground">{permissionDetails[action]}</span>
          </span>
        </label>
      ))}
    </div>
  )
}

/** The token, shown this once, then two ways to use it: with pb, and with any HTTP client. */
function Created({ name, secret }: { name: string; secret: string }) {
  const api = useApiQuery(clientConfigQuery).data?.issuer
  const router = useRouter()
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading title={`Token ${name} created`} />
      <OneTimeSecret
        secrets={[{ value: secret, copyLabel: "Copy token" }]}
        onDone={() => router.push(apiTokensPage.href)}
        className="gap-6"
        start
      >
        <section className="flex flex-col gap-3">
          <SectionHeading title="Use it" />
          <span className="text-sm text-muted-foreground">With pb</span>
          <CommandBlock command={`pb login --api-token ${secret}`} />
          {api && (
            <>
              <span className="text-sm text-muted-foreground">With the API</span>
              <CommandBlock command={`curl -H "Authorization: Bearer ${secret}" ${api}/v1/machines`} />
            </>
          )}
        </section>
      </OneTimeSecret>
    </section>
  )
}
