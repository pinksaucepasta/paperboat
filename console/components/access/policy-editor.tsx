"use client"

import { useQuery } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"
import {
  configSyncProblems,
  hasComments,
  parsePolicy,
  readOnlyNote,
  savedBy,
  savePolicy,
  setDefaultAccess,
  validatePolicy,
  type DefaultAccess,
  type Policy,
  type Validation,
} from "@/lib/policy"
import { ChangesDialog } from "@/components/access/changes-dialog"
import { Choice } from "@/components/choice"
import { SchemaHelp } from "@/components/schema-help"
import { Time } from "@/components/time"
import { audienceOf, audiences, useBrowserGated } from "@/components/tunnels/free-browser-gate"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { ErrorMessage } from "@/components/error-reference"
import { cn } from "@/lib/utils"
import { useShellState } from "@/lib/use-shell-state"

/** The policy as a file: a plain editor with line numbers, checked by the server as you type. */
export function PolicyEditor({
  workspace,
  policy,
  text,
  added,
  onChange,
  onSaved,
}: {
  workspace: string
  policy: Policy
  text: string
  /** The text is the saved file with one rule added by a link ("Allow others"). */
  added?: boolean
  onChange: (text: string) => void
  onSaved: () => void
}) {
  const editable = policy.can_edit === "all"
  const [checked, setChecked] = useState(text)
  const [reviewing, setReviewing] = useShellState("access/policy-editor.tsx:reviewing", false)
  useEffect(() => {
    const timer = setTimeout(() => setChecked(text), 800)
    return () => clearTimeout(timer)
  }, [text])
  const validation = useQuery({
    queryKey: ["policy-validate", workspace, checked],
    queryFn: ({ signal }) => validatePolicy(workspace, checked, signal),
    // The saved file was validated when it was saved; Validate still asks.
    enabled: checked !== policy.policy,
    staleTime: Infinity,
    retry: false,
  })
  const dirty = text !== policy.policy
  const formattable = parsePolicy(text) !== undefined && !hasComments(text)
  const note = readOnlyNote(policy)

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-2 text-sm text-muted-foreground">
        <span className="min-w-40 flex-1">
          Version {policy.version} · saved <Time iso={policy.updated_at} relative />
          {savedBy(policy)}
        </span>
        {editable && (
          <>
            <SchemaHelp file="policy" />
            <Button
              variant="outline"
              size="lg"
              disabled={!formattable}
              title={formattable ? undefined : "Format works on a file without comments that parses"}
              onClick={() => onChange(JSON.stringify(parsePolicy(text), null, 2) + "\n")}
            >
              Format
            </Button>
            <Button
              variant="outline"
              size="lg"
              onClick={() => (checked === text ? validation.refetch() : setChecked(text))}
            >
              Validate
            </Button>
            <Button variant="outline" size="lg" disabled={!dirty} onClick={() => onChange(policy.policy)}>
              Discard
            </Button>
            <Button size="lg" disabled={!dirty} onClick={() => setReviewing(true)}>
              Review changes
            </Button>
          </>
        )}
      </div>
      {note && <p className="text-sm text-muted-foreground">{note}</p>}
      {added && (
        <p className="text-sm" role="status">
          A rule for every member was added at the top of “rules”. Change who it is for, then review and save.
          {workspace !== "personal" &&
            (parsePolicy(text) as { allow_private_access?: boolean } | undefined)?.allow_private_access !== true &&
            text.includes('"private_access"') &&
            " It has no effect until “allow_private_access” is true in this file."}
        </p>
      )}
      <DefaultAccessRow text={text} onChange={editable ? onChange : undefined} />
      <CodeArea value={text} onChange={editable ? onChange : undefined} />
      {(dirty || !validation.isPending || validation.isFetching) && (
        <ValidationResult
          validation={validation.data}
          error={validation.error}
          checking={validation.isFetching || checked !== text}
        />
      )}
      {reviewing && (
        <ChangesDialog
          workspace={workspace}
          title="Review changes"
          verb="Save"
          review={(signal) => validatePolicy(workspace, text, signal)}
          run={(fields) => savePolicy(workspace, { policy: text, expected_version: policy.version, ...fields })}
          onClose={() => setReviewing(false)}
          onDone={() => {
            setReviewing(false)
            onSaved()
          }}
        />
      )}
    </div>
  )
}

/** The editor before its file is known: its own buttons and labels, with placeholders for what the file says. */
export function PolicyEditorSkeleton() {
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-2 text-sm">
        <span className="min-w-40 flex-1">
          <Skeleton className="h-3 w-64 max-w-full" />
        </span>
        <SchemaHelp file="policy" />
        {["Format", "Validate", "Discard"].map((label) => (
          <Button key={label} variant="outline" size="lg" disabled>
            {label}
          </Button>
        ))}
        <Button size="lg" disabled>
          Review changes
        </Button>
      </div>
      <DefaultAccessRow />
      <Skeleton className="h-[32rem] rounded-lg" />
    </div>
  )
}

/**
 * Who can open a new tunnel when nobody chooses: the file's "default_access", changed in its text (absent while it loads).
 * The file has it for tunnels with and without a time limit; here they are one, and set together.
 */
function DefaultAccessRow({ text, onChange }: { text?: string; onChange?: (text: string) => void }) {
  const gated = useBrowserGated()
  const file = text === undefined ? undefined : parsePolicy(text)
  const { previews = "public", tunnels = "public" } = file?.default_access ?? {}
  // Where the plan limits browsers, private and public are both "Only me": the one the file has is offered.
  const modes = gated ? ([tunnels === "private" ? "private" : "public", "team"] as const) : (["private", "public", "team"] as const)
  const options = modes.map((mode) => ({ value: mode, ...audiences[audienceOf(mode, gated)] }))
  return (
    <div className="flex flex-wrap items-center gap-x-6 gap-y-2 text-sm" data-default-access>
      <span className="text-muted-foreground">Who can open a new tunnel, unless its creator chooses</span>
      {text === undefined ? (
        <Skeleton className="h-3 w-40" />
      ) : (
        <Choice
          name="default-access"
          title="Who can open a new tunnel"
          label={previews === tunnels ? undefined : "Set apart in the file"}
          value={previews === tunnels ? tunnels : ""}
          options={onChange && file ? options : options.filter((option) => option.value === tunnels)}
          onChange={(mode) => {
            const once = setDefaultAccess(text, "previews", mode as DefaultAccess["previews"])
            const next = once && setDefaultAccess(once, "tunnels", mode as DefaultAccess["previews"])
            if (next !== undefined) onChange?.(next)
          }}
        />
      )}
    </div>
  )
}

export function ValidationResult({
  validation,
  error,
  checking,
}: {
  validation: Validation | undefined
  error: Error | null
  checking: boolean
}) {
  if (error)
    return (
      <p className="text-sm text-destructive">
        <ErrorMessage error={error} />
      </p>
    )
  if (!validation) return <p className="text-sm text-muted-foreground">Checking…</p>
  const { passed, failed } = validation.tests
  return (
    <div className="flex flex-col gap-2 text-sm" data-policy-validation={validation.valid ? "valid" : "invalid"}>
      <p className={validation.valid ? "text-muted-foreground" : "text-destructive"}>
        {checking ? "Checking… " : ""}
        {validation.errors.length > 0
          ? `${validation.errors.length} ${validation.errors.length === 1 ? "error" : "errors"}.`
          : validation.valid && "No errors."}
        {passed + failed > 0 && ` Tests: ${passed} passed${failed ? `, ${failed} failed` : ""}.`}
      </p>
      {validation.errors.length > 0 && (
        <ul className="flex flex-col border-t border-divider">
          {validation.errors.map((problem, index) => (
            <li key={index} className="flex flex-wrap items-baseline gap-x-3 border-b border-divider py-1.5">
              <span className="font-mono text-xs">{problem.path || "/"}</span>
              <span className="font-mono text-xs text-muted-foreground">{problem.code}</span>
              <span className="min-w-0 flex-1">
                {(problem.path.startsWith("/config_sync") && configSyncProblems[problem.code]) || problem.message}
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

/** A monospace textarea with a line-number gutter that scrolls with it. Read-only without `onChange`. */
export function CodeArea({
  value,
  onChange,
  compact,
}: {
  value: string
  onChange?: (value: string) => void
  compact?: boolean
}) {
  const gutter = useRef<HTMLDivElement>(null)
  const lines = value.split("\n").length
  return (
    <div
      className={cn(
        "flex overflow-hidden surface rounded-lg font-mono text-xs leading-5",
        compact ? "h-64" : "h-[32rem]",
      )}
    >
      <div
        ref={gutter}
        aria-hidden
        className="shrink-0 overflow-hidden py-3 pr-3 pl-3 text-right text-muted-foreground tabular-nums select-none"
      >
        {Array.from({ length: lines }, (_, i) => (
          <div key={i}>{i + 1}</div>
        ))}
      </div>
      <textarea
        aria-label="Policy file"
        className="min-w-0 flex-1 resize-none bg-transparent py-3 pr-3 whitespace-pre outline-none"
        value={value}
        readOnly={!onChange}
        spellCheck={false}
        autoCapitalize="off"
        autoComplete="off"
        wrap="off"
        onChange={(event) => onChange?.(event.target.value)}
        onScroll={(event) => {
          if (gutter.current) gutter.current.scrollTop = event.currentTarget.scrollTop
        }}
      />
    </div>
  )
}
