"use client"

import { ArrowSquareOutIcon } from "@phosphor-icons/react"
import { useQueryClient } from "@tanstack/react-query"
import { useState, type ReactNode } from "react"
import { useApiQuery } from "@/lib/api"
import { connectToken, githubStatusQuery, useGitHubConnect, type GitHubAccount } from "@/lib/github"
import { FormDialog } from "@/components/form-dialog"
import { Button } from "@/components/button"
import { Input } from "@/components/input"
import { Field, FieldLabel } from "@/components/ui/field"

/**
 * Connect a GitHub account, or connect one (its id) again: leaves for GitHub, or, on a server without a GitHub app, opens
 * the dialog that takes an access token. The caller renders `dialog`.
 */
export function useConnectGitHub(returnTo: string) {
  const leave = useGitHubConnect(returnTo)
  const tokenUrl = useApiQuery(githubStatusQuery).data?.token_url
  const [open, setOpen] = useState(false)
  return {
    start: (account?: string) => (tokenUrl ? setOpen(true) : leave.mutate(account)),
    /** Busy from the click until the browser has left for GitHub (success only starts the navigation). */
    leaving: leave.isPending || leave.isSuccess,
    account: leave.variables,
    error: leave.error,
    dialog: tokenUrl && open && <GitHubTokenDialog url={tokenUrl} close={() => setOpen(false)} />,
  }
}

/** Why something connected before the server got its GitHub app, or lost it, has to be connected again. */
export function SignInChanged({ byToken, children }: { byToken: boolean; children: ReactNode }) {
  return (
    <p className="border-b border-divider py-3 text-sm" data-github="sign-in-changed">
      <span className="font-medium">
        {byToken ? "This server now uses GitHub access tokens." : "This server now signs in to GitHub."}
      </span>{" "}
      <span className="text-muted-foreground">{children}</span>
    </p>
  )
}

/** GitHub's list of the person's tokens, on the repository's own host. */
export const GitHubTokensLink = ({ repository, children }: { repository: { url: string }; children: ReactNode }) => (
  <a href={new URL("/settings/personal-access-tokens", repository.url).href} target="_blank" rel="noreferrer noopener">
    {children}
  </a>
)

/** Takes the access token a person made at `url`. `link` is the pb request this answers. */
export function GitHubTokenDialog({
  url,
  link,
  onDone,
  close,
}: {
  url: string
  link?: { id: string; token: string }
  onDone?: (account?: GitHubAccount) => void
  close: () => void
}) {
  const queryClient = useQueryClient()
  return (
    <TokenDialog
      title="Connect GitHub"
      url={url}
      choose="your config repository"
      contents="Read and write"
      note="Machines that sync get this token, so choose only the repositories you want to sync."
      close={close}
      run={async (token) => {
        const { connected_account_id, ...status } = await connectToken(token, link)
        queryClient.setQueryData(githubStatusQuery.queryKey, status)
        void queryClient.invalidateQueries({ queryKey: ["config-sync"] })
        onDone?.(status.accounts.find((account) => account.id === connected_account_id))
      }}
    />
  )
}

/** Takes a fine-grained access token: a button to GitHub's filled-in page, what to choose there, and the field. */
export function TokenDialog({
  title,
  url,
  choose,
  contents,
  note,
  run,
  close,
  source,
}: {
  title: string
  url: string
  /** The repository to select for the token. */
  choose: string
  /** The Contents permission it needs. */
  contents: "Read-only" | "Read and write"
  note: string
  run: (token: string) => Promise<unknown>
  close: () => void
  /** Chooses another way than GitHub. */
  source?: ReactNode
}) {
  const [token, setToken] = useState("")
  return (
    <FormDialog
      title={title}
      action="Connect"
      pending="Connecting…"
      close={close}
      valid={token.trim() !== ""}
      run={() => run(token.trim())}
    >
      {() => (
        <>
          {source}
          <p className="text-sm text-muted-foreground">Make an access token on GitHub, then paste it here.</p>
          <Button
            type="button"
            variant="outline"
            size="lg"
            className="self-start"
            nativeButton={false}
            render={<a href={url} target="_blank" rel="noreferrer noopener" />}
          >
            Make a token on GitHub
            <ArrowSquareOutIcon data-icon="inline-end" />
          </Button>
          <p className="text-sm text-muted-foreground">
            Under <span className="font-medium text-foreground">Repository access</span>, choose{" "}
            <span className="font-medium text-foreground">Only select repositories</span>, then {choose}. The{" "}
            <span className="font-medium text-foreground">Contents</span> permission is{" "}
            <span className="font-medium text-foreground">{contents}</span>. Give it no other permission.
          </p>
          <Field className="gap-1.5">
            <FieldLabel htmlFor="github-token">Access token</FieldLabel>
            <Input
              id="github-token"
              type="password"
              autoComplete="off"
              maxLength={255}
              value={token}
              onChange={(event) => setToken(event.target.value)}
            />
            <p className="text-xs text-muted-foreground">{note}</p>
          </Field>
        </>
      )}
    </FormDialog>
  )
}
