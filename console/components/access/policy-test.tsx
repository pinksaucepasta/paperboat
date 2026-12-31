"use client"

import { useInfiniteQuery, useMutation, useQuery } from "@tanstack/react-query"
import Link from "next/link"
import { meQuery, useApiQuery, useWorkspace } from "@/lib/api"
import {
  actionLabels,
  apiTokensQuery,
  explainPolicy,
  guardrailLabels,
  personName,
  reasonLabels,
  validatePolicy,
  type Policy,
} from "@/lib/policy"
import { recipesQuery } from "@/lib/recipes"
import { FieldName } from "@/components/fields"
import { MemberPicker } from "@/components/member-picker"
import { SimpleSelect } from "@/components/select"
import { Section } from "@/components/section"
import { Button } from "@/components/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { ErrorMessage } from "@/components/error-reference"
import { Label } from "@/components/label"
import { useCount } from "@/lib/last-count"
import { TextSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"
import { useShellState } from "@/lib/use-shell-state"

const fields = "grid gap-4 sm:grid-cols-2 lg:flex lg:flex-wrap lg:items-end lg:[&>[data-slot=field]]:w-52"

/** The form before the policy that names what it offers is there. */
export function LoadingPolicyTest() {
  const tokens = useCount("test-tokens", undefined) > 0
  const recipes = useCount("test-recipes", undefined) > 0
  return (
    <div className="flex flex-col gap-10" inert>
      <div className={fields}>
        {["Who", "Where", "Action"].map((label) => (
          <Field key={label} className="gap-1.5">
            <FieldLabel>{label}</FieldLabel>
            <Skeleton className="h-8" />
          </Field>
        ))}
        {[tokens && "API token", recipes && "Recipe"].map(
          (label) =>
            label && (
              <Field key={label} className="gap-1.5">
                <FieldName htmlFor="" optional>
                  {label}
                </FieldName>
                <Skeleton className="h-8" />
              </Field>
            ),
        )}
        <div className="flex flex-wrap items-center gap-3 sm:col-span-2">
          <Button size="lg" className="ml-auto lg:ml-0" disabled>
            Test
          </Button>
        </div>
      </div>
      <Section title="Tests in the policy file">
        <div className="py-3">
          <TextSkeleton className="w-32" />
        </div>
      </Section>
    </div>
  )
}

/** "May this person do this here, and why": explain against the saved policy or the unsaved draft. */
export function PolicyTest({ workspace, policy, draft }: { workspace: string; policy: Policy; draft?: string }) {
  const role = useWorkspace()?.role
  const me = useApiQuery(meQuery).data
  const tokens = useInfiniteQuery(apiTokensQuery(workspace, "active"))
  const recipesRead = useQuery(recipesQuery(workspace))
  const recipes = recipesRead.data ?? []
  const live = tokens.data?.pages.flatMap((page) => page.items) ?? []
  const tokensShown =
    useCount("test-tokens", tokens.isPending ? undefined : Number(live.length > 0 || tokens.hasNextPage)) > 0
  const recipesShown = useCount("test-recipes", recipesRead.isPending ? undefined : Number(recipes.length > 0)) > 0
  const admin = role === "owner" || role === "admin"
  const users = admin ? policy.names.users : me ? [me.email] : []
  const team = workspace !== "personal"
  const targets = [
    ...policy.names.machines.map((name) => `machine:${name}`),
    ...policy.names.services.map((name) => `service:${name}`),
    ...policy.names.tunnels.map((name) => `tunnel:${name}`),
    ...(team ? ["env:team"] : []),
  ]
  const [src, setSrc] = useShellState("access/policy-test.tsx:src", "")
  const [dst, setDst] = useShellState("access/policy-test.tsx:dst", "")
  const [action, setAction] = useShellState("access/policy-test.tsx:action", "terminal")
  const [port, setPort] = useShellState("access/policy-test.tsx:port", "")
  const [token, setToken] = useShellState("access/policy-test.tsx:token", "")
  const [recipe, setRecipe] = useShellState("access/policy-test.tsx:recipe", "")
  const [useDraft, setUseDraft] = useShellState("access/policy-test.tsx:useDraft", Boolean(draft))
  const who = src || users[0] || ""
  const where = dst || targets[0] || ""
  const actions =
    where === "env:team"
      ? policy.actions.env
      : where.startsWith("machine:")
        ? policy.actions.machine
        : where.startsWith("service:")
          ? policy.actions.service
          : policy.actions.tunnel
  const chosen = actions.includes(action) ? action : (actions[0] ?? "")
  const portNumber = Number(port)
  const portValid =
    chosen !== "private_access" ||
    port === "" ||
    (Number.isInteger(portNumber) && portNumber >= 1 && portNumber <= 65535)
  const text = useDraft && draft ? draft : policy.policy

  const explain = useMutation({
    mutationFn: () =>
      explainPolicy(workspace, {
        ...(useDraft && draft ? { policy: draft } : {}),
        src: `user:${who}`,
        dst: where,
        action: chosen,
        ...(chosen === "private_access" && port ? { port: portNumber } : {}),
        ...(token ? { api_token: token } : {}),
        ...(recipe ? { recipe } : {}),
      }),
  })
  const tests = useQuery({
    queryKey: ["policy-validate", workspace, text],
    queryFn: ({ signal }) => validatePolicy(workspace, text, signal),
    staleTime: Infinity,
    retry: false,
  })
  const decision = explain.data?.decision

  return (
    <div className="flex flex-col gap-10">
      <form
        className={fields}
        onSubmit={(event) => {
          event.preventDefault()
          if (who && where && portValid) explain.mutate()
        }}
      >
        <Field className="gap-1.5">
          <FieldLabel htmlFor="test-who">Who</FieldLabel>
          {admin && team ? (
            <MemberPicker
              team={workspace}
              value={who && personName(policy.names, who)}
              placeholder="Choose a member"
              name={({ email }) => personName(policy.names, email ?? "")}
              chosen={({ email }) => email?.toLowerCase() === who.toLowerCase()}
              onPick={({ email }) => email && setSrc(email)}
            />
          ) : (
            <SimpleSelect
              id="test-who"
              name="who"
              value={who || null}
              disabled={users.length === 0}
              onValueChange={setSrc}
              options={users.map((user) => ({ value: user, label: personName(policy.names, user) }))}
            />
          )}
        </Field>
        <Field className="gap-1.5">
          <FieldLabel htmlFor="test-target">Where</FieldLabel>
          <SimpleSelect
            id="test-target"
            name="target"
            value={where || null}
            placeholder="Nothing to test yet"
            disabled={targets.length === 0}
            onValueChange={setDst}
            options={targets.map((target) => ({ value: target, label: target.replace(/^machine:/, "") }))}
          />
        </Field>
        <Field className="gap-1.5">
          <FieldLabel htmlFor="test-action">Action</FieldLabel>
          <SimpleSelect
            id="test-action"
            name="action"
            value={chosen || null}
            disabled={actions.length === 0}
            onValueChange={setAction}
            options={actions.map((id) => ({ value: id, label: actionLabels[id] ?? id }))}
          />
        </Field>
        {chosen === "private_access" && (
          <Field className="gap-1.5">
            <FieldName htmlFor="test-port" optional>
              Port
            </FieldName>
            <Input
              id="test-port"
              inputMode="numeric"
              placeholder="5432"
              value={port}
              onChange={(event) => setPort(event.target.value.trim())}
            />
            {!portValid && <span className="text-xs text-destructive">A port from 1 to 65535.</span>}
          </Field>
        )}
        {tokensShown && (
          <Field className="gap-1.5">
            <FieldName htmlFor="test-token" optional>
              API token
            </FieldName>
            <SimpleSelect
              id="test-token"
              name="token"
              value={token || "none"}
              onValueChange={(next) => setToken(next === "none" ? "" : next)}
              options={[{ value: "none", label: "None" }, ...live.map((t) => ({ value: t.id, label: t.name }))]}
            />
            {tokens.hasNextPage && (
              <Button
                type="button"
                variant="secondary"
                className="self-start"
                onClick={() => tokens.fetchNextPage()}
                disabled={tokens.isFetchingNextPage}
              >
                {tokens.isFetchingNextPage ? "Loading…" : "Load more tokens"}
              </Button>
            )}
          </Field>
        )}
        {recipesShown && (
          <Field className="gap-1.5">
            <FieldName htmlFor="test-recipe" optional>
              Recipe
            </FieldName>
            <SimpleSelect
              id="test-recipe"
              name="recipe"
              value={recipe || "none"}
              onValueChange={(next) => setRecipe(next === "none" ? "" : next)}
              options={[{ value: "none", label: "None" }, ...recipes.map((r) => ({ value: r.name, label: r.name }))]}
            />
          </Field>
        )}
        <div className="flex flex-wrap items-center gap-3 sm:col-span-2">
          {draft && (
            <Label className="flex items-center gap-2 text-sm">
              <Checkbox checked={useDraft} onCheckedChange={(on) => setUseDraft(Boolean(on))} />
              Test your unsaved changes
            </Label>
          )}
          <Button
            type="submit"
            size="lg"
            className="ml-auto lg:ml-0"
            disabled={!who || !where || !chosen || !portValid || explain.isPending}
          >
            {explain.isPending ? "Testing…" : "Test"}
          </Button>
        </div>
      </form>

      {explain.isError && (
        <p className="text-sm text-destructive">
          <ErrorMessage error={explain.error} />
        </p>
      )}
      {decision && (
        <div
          className="flex flex-col gap-1 surface rounded-lg p-4 text-sm"
          data-decision={decision.allowed ? "allowed" : "denied"}
        >
          <span
            className={
              decision.allowed ? "text-lg font-semibold text-success" : "text-lg font-semibold text-destructive"
            }
          >
            {decision.allowed ? "Allowed" : "Denied"}
          </span>
          {decision.allowed && decision.key_delivered === false && (
            <span data-key-delivered="false">
              The team ENV key isn’t delivered to them yet.{" "}
              <Link href="/environment/settings" className="underline underline-offset-2">
                Give them the key
              </Link>
            </span>
          )}
          <span>
            {decision.guardrail
              ? (guardrailLabels[decision.guardrail] ?? decision.guardrail)
              : (reasonLabels[decision.reason] ?? decision.reason)}
          </span>
          {decision.rules && decision.rules.length > 0 && (
            <span className="font-mono text-xs text-muted-foreground">{decision.rules.join(", ")}</span>
          )}
        </div>
      )}

      <Section title={useDraft && draft ? "Tests in your unsaved file" : "Tests in the policy file"}>
        <div className="py-3 text-sm" data-policy-tests>
          {tests.isPending ? (
            <span className="text-muted-foreground">Running…</span>
          ) : tests.isError ? (
            <span className="text-destructive">
              <ErrorMessage error={tests.error} />
            </span>
          ) : tests.data.tests.passed + tests.data.tests.failed === 0 ? (
            <span className="text-muted-foreground">The file has no tests.</span>
          ) : (
            <>
              <span className={tests.data.tests.failed ? "text-destructive" : undefined}>
                {tests.data.tests.passed} passed, {tests.data.tests.failed} failed
              </span>
              <ul className="mt-2 flex flex-col">
                {tests.data.errors
                  .filter((problem) => problem.code === "test_failed")
                  .map((problem) => (
                    <li key={problem.path} className="flex gap-3 border-b border-divider py-1.5">
                      <span className="font-mono text-xs">{problem.path}</span>
                      <span>{problem.message}</span>
                    </li>
                  ))}
              </ul>
            </>
          )}
        </div>
      </Section>
    </div>
  )
}
