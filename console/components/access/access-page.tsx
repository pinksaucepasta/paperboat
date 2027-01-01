"use client"

import { ShieldCheckIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import { useLayoutEffect } from "react"
import { useCount } from "@/lib/last-count"
import { useWorkspaceId } from "@/lib/workspace"
import { meQuery, useApiQuery, useWorkspace, workspacesQuery } from "@/lib/api"
import { teamRepositoriesQuery } from "@/lib/config-sync"
import { withAllowRule } from "@/lib/policy-rule"
import { notOnServer, PolicyError, policyHidden, policyQuery } from "@/lib/policy"
import { Agents } from "@/components/access/agents"
import { ApiTokens } from "@/components/access/api-tokens"
import { MyAccess } from "@/components/access/my-access"
import { PolicyEditor, PolicyEditorSkeleton } from "@/components/access/policy-editor"
import { LoadingVersions, PolicyHistory } from "@/components/access/policy-history"
import { useUrlFilter, useUrlRequest } from "@/components/list-toolbar"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { LoadingPolicyTest, PolicyTest } from "@/components/access/policy-test"
import { TeamAgents } from "@/components/access/team-agents"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

const tabs = [
  { id: "file", title: "Policy file" },
  { id: "test", title: "Test" },
  { id: "history", title: "History" },
  { id: "tokens", title: "API tokens" },
  { id: "agents", title: "AI agents" },
] as const
/** For a member who may not see the policy. */
const memberTabs = [{ id: "mine", title: "What you can reach" }, tabs[3], tabs[4]] as const

type Draft = { workspace: string; base: number; text: string; allow: string }
/** Where an account's unsaved file waits while the page reloads for a new release's files. */
const draftKey = (account: string) => `pb-policy-draft:${account}`

/** The file that waited, once; none where the browser keeps nothing. */
function waitingDraft(account: string): Draft | null {
  try {
    const waiting = sessionStorage.getItem(draftKey(account))
    sessionStorage.removeItem(draftKey(account))
    return JSON.parse(waiting ?? "null") as Draft | null
  } catch {
    return null
  }
}

export type AccessTab = (typeof tabs | typeof memberTabs)[number]["id"]

/**
 * Workspace → Access: who and what gets in. One policy per workspace (the file, a tester and its history), and the API
 * tokens and AI agents. Those two need no right to see the policy: without it the page has them and what the member can
 * reach.
 */
export function AccessPage() {
  const workspace = useWorkspace()
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const queryClient = useQueryClient()
  const policy = useApiQuery(policyQuery(workspace?.id ?? ""))
  const [wanted, setTab] = useUrlFilter("tab", "file")
  const hidden = useCount("hidden", policy.data || policy.error ? Number(policyHidden(policy.error)) : undefined) === 1
  const every: readonly { id: AccessTab; title: string }[] = hidden ? memberTabs : tabs
  const team = workspace ? workspace.kind === "team" : workspaceId !== "personal"
  const tab: AccessTab = (every.find((entry) => entry.id === wanted) ?? every[0]).id
  // "Allow others" and "Assign machines" open this page with their rule written, unsaved, until it is saved or
  // discarded.
  const [allow, allowDone] = useUrlRequest("allow")
  // A `config_sync` link names a repository the team connected; its name comes from the team's own list.
  const repositories = useApiQuery({
    ...teamRepositoriesQuery(workspace?.id ?? ""),
    enabled: workspace?.kind === "team" && allow.includes(":config_sync@"),
  })
  // The unsaved file lives here so Test can try it and switching tabs keeps it.
  const [draft, setDraft] = useShellState<Draft | null>("access/access-page.tsx:draft", null)
  const account = useApiQuery(meQuery).data?.id
  // Before the page replaces the shell, which hands on only what is set by then.
  useLayoutEffect(() => {
    const waiting = account && waitingDraft(account)
    if (waiting) setDraft((now) => now ?? waiting)
  }, [account, setDraft])

  const data = policy.data
  const kept = data && draft?.workspace === workspace?.id && draft?.base === data.version ? draft : undefined
  const edited = kept?.text ?? data?.policy
  // A link opened after the edits began adds its rule to them; one they already began from is not added twice.
  const proposed =
    workspace && edited !== undefined && allow && kept?.allow !== allow && data?.can_edit === "all"
      ? withAllowRule(edited, workspace.id, allow, repositories.data?.items)
      : undefined
  const text = proposed ?? edited
  const settle = () => {
    setDraft(null)
    allowDone()
  }

  return (
    <div className="flex flex-col gap-6">
      <PageTabs
        label="Access"
        value={tab}
        onChange={setTab}
        tabs={every.map((entry) => ({
          ...entry,
          mark: entry.id === "file" && data && text !== data.policy && (
            <span aria-label="Unsaved changes" className="size-1.5 rounded-full bg-primary" role="img" />
          ),
        }))}
      />
      <div {...tabPanelProps(tab)}>
        {tab === "tokens" ? (
          <ApiTokens />
        ) : tab === "agents" ? (
          <div className="flex flex-col gap-8">
            <Agents />
            {team && <TeamAgents team={workspace?.id ?? workspaceId} />}
          </div>
        ) : tab === "mine" ? (
          <MyAccess workspace={workspace?.id ?? workspaceId} />
        ) : policy.isError ? (
          <PolicyUnavailable error={policy.error} />
        ) : !workspace || !data || text === undefined ? (
          tab === "file" ? (
            <PolicyEditorSkeleton workspace={workspace?.id} />
          ) : tab === "history" ? (
            <LoadingVersions />
          ) : (
            <LoadingPolicyTest />
          )
        ) : tab === "file" ? (
          <PolicyEditor
            workspace={workspace.id}
            policy={data}
            text={text}
            // Back to the saved file, the link is done with: following it again adds its rule again.
            onChange={(next) =>
              next === data.policy
                ? settle()
                : setDraft({ workspace: workspace.id, base: data.version, text: next, allow })
            }
            added={text !== proposed ? undefined : allow.includes(":config_sync@") ? "config_sync" : "rules"}
            onSaved={() => {
              settle()
              // The create forms start from the workspace's default access.
              void queryClient.invalidateQueries({ queryKey: workspacesQuery.queryKey })
            }}
          />
        ) : tab === "test" ? (
          <PolicyTest workspace={workspace.id} policy={data} draft={text !== data.policy ? text : undefined} />
        ) : (
          <PolicyHistory
            workspace={workspace.id}
            policy={data}
            keepDraft={() => {
              if (!kept) return
              if (!account) throw new Error("Your account is still loading. Try again.")
              sessionStorage.setItem(draftKey(account), JSON.stringify(kept))
            }}
          />
        )}
      </div>
    </div>
  )
}

function PolicyUnavailable({ error }: { error: Error }) {
  const missing = error instanceof PolicyError && error.code === notOnServer
  return (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <ShieldCheckIcon />
        </EmptyMedia>
        <EmptyTitle>{missing ? "Access policy isn’t available on this server yet" : "Couldn’t load access"}</EmptyTitle>
        {!missing && (
          <EmptyDescription>
            <ErrorMessage error={error} />
          </EmptyDescription>
        )}
      </EmptyHeader>
    </Empty>
  )
}
