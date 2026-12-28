"use client"

import { CheckCircleIcon, CircleNotchIcon, GithubLogoIcon, XCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { useSearchParams } from "next/navigation"
import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react"
import { ApiError, meQuery, useApiQuery } from "@/lib/api"
import { teamReconnect, teamReconnectQuery } from "@/lib/config-sync"
import {
  approveLink,
  cancelLink,
  githubCallbackQuery,
  githubErrors,
  githubStatusQuery,
  reviewLink,
  startedConnect,
  useGitHubConnect,
  type GitHubAccount,
} from "@/lib/github"
import { safeReturnPath } from "@/lib/return-path"
import { useTimeFormat } from "@/lib/use-time-format"
import { GitHubTokenDialog } from "@/components/github/github-token"
import { BrandScreen, Heading, Outcome, brandPrimary, brandSecondary } from "@/components/brand-screen"
import { Button } from "@/components/button"
import { ErrorMessage, ErrorReference } from "@/components/error-reference"

/** The link's secret travels in the fragment (never sent to a server or a link preview). */
function useFragment(): string {
  return useSyncExternalStore(
    (notify) => {
      window.addEventListener("hashchange", notify)
      return () => window.removeEventListener("hashchange", notify)
    },
    () => window.location.hash.slice(1),
    () => "",
  )
}

const startAgain = "Run the pb command again to get a new link."

/**
 * The page `pb` opens to connect GitHub (/github/connect?link=…#token). Reading the request uses
 * nothing up, so a reload or a link preview can't break it; Approve sends you to GitHub, which
 * returns to /github/callback.
 */
export function GitHubConnect() {
  const link = useSearchParams().get("link") ?? ""
  const token = useFragment()
  return <BrandScreen>{link && token ? <Review link={link} token={token} /> : <Missing />}</BrandScreen>
}

function Missing() {
  return (
    <Outcome icon={<XCircleIcon className="size-8 text-white" />} title="This link is incomplete">
      Open the whole link your terminal printed. {startAgain}
    </Outcome>
  )
}

function Review({ link, token }: { link: string; token: string }) {
  const time = useTimeFormat()
  const review = useQuery({
    queryKey: ["github-link", link],
    queryFn: ({ signal }) => reviewLink(link, token, signal),
    retry: false,
  })
  const approve = useMutation({
    mutationFn: () => approveLink(link, token),
    onSuccess: ({ authorization_url }) => window.location.assign(authorization_url),
  })
  const cancel = useMutation({ mutationFn: () => cancelLink(link, token) })
  const [pasting, setPasting] = useState(false)
  /** Connected with an access token, on a server without a GitHub app. */
  const [connected, setConnected] = useState<{ login?: string }>()

  if (connected) return <Connected login={connected.login} byPb />
  if (review.isPending) return <CircleNotchIcon className="mx-auto size-5 animate-spin text-white/75" />
  if (review.isError) return <Problem error={review.error} />
  if (cancel.isSuccess) {
    return (
      <Outcome icon={<XCircleIcon className="size-8 text-white" />} title="GitHub not connected">
        You cancelled it. {startAgain}
      </Outcome>
    )
  }
  if (approve.isSuccess) {
    return (
      <Outcome icon={<CircleNotchIcon className="size-8 animate-spin text-white" />} title="Opening GitHub…">
        GitHub asks you to authorize access, then brings you back here.
      </Outcome>
    )
  }

  const data = review.data
  const failed = approve.error ?? cancel.error
  return (
    <div className="flex flex-col gap-6">
      <GithubLogoIcon className="size-9 text-white" weight="fill" />
      <Heading
        title="Connect GitHub"
        text={
          <>
            For <span className="font-medium text-white">{data.account_email}</span>, requested by{" "}
            <code className="font-mono">pb</code> on <span className="font-medium text-white">{data.machine_name}</span>{" "}
            {time.relative(data.requested_at)}.
          </>
        }
      />
      <p className="text-sm text-white/75">Approve only if you just started this from your terminal.</p>
      {failed && (
        <p className="text-sm text-white">
          {
            <ErrorMessage
              error={failed}
              message={failed instanceof ApiError ? (githubErrors[failed.code] ?? failed.message) : failed.message}
            />
          }
        </p>
      )}
      <div className="flex gap-3">
        <Button
          size="lg"
          className={`flex-1 ${brandSecondary}`}
          disabled={approve.isPending || cancel.isPending}
          onClick={() => cancel.mutate()}
        >
          Cancel
        </Button>
        <Button
          size="lg"
          className={`flex-1 ${brandPrimary}`}
          disabled={approve.isPending || cancel.isPending}
          onClick={() => (data.token_url ? setPasting(true) : approve.mutate())}
        >
          {approve.isPending ? "Opening GitHub…" : "Approve"}
        </Button>
      </div>
      {data.token_url && pasting && (
        <GitHubTokenDialog
          url={data.token_url}
          link={{ id: link, token }}
          onDone={(account) => setConnected({ login: account?.login })}
          close={() => setPasting(false)}
        />
      )}
    </div>
  )
}

function Connected({
  login,
  byPb,
  team,
}: {
  login?: string
  byPb: boolean
  /** The team's repository it was for, connected again or refused. */
  team?: { name: string; error?: Error } | null
}) {
  if (team?.error)
    return (
      <Outcome icon={<XCircleIcon className="size-8 text-white" />} title="Not connected yet">
        Your GitHub account <span className="font-medium text-white">{login}</span> is connected. The team’s repository{" "}
        {team.name} is not. <ErrorMessage error={team.error} /> Then use Connect again in Config sync.
      </Outcome>
    )
  return (
    <Outcome icon={<CheckCircleIcon className="size-8 text-white" />} title="GitHub connected">
      Connected as <span className="font-medium text-white">{login ?? "your GitHub account"}</span>.
      {team && ` The team’s repository ${team.name} is connected again.`}
      {byPb && " If you started this from pb, return to your terminal."}
    </Outcome>
  )
}

function Problem({ error }: { error: Error }) {
  const code = error instanceof ApiError ? error.code : ""
  const expired = code === "github_link_expired"
  return (
    <Outcome
      icon={<XCircleIcon className="size-8 text-white" />}
      title={
        expired ? "This link expired" : code === "github_link_used" ? "Already done" : "Couldn’t open this request"
      }
    >
      {githubErrors[code] ?? error.message} {code === "github_link_other_account" ? "" : startAgain}
      <ErrorReference error={error} />
    </Outcome>
  )
}

/**
 * Connecting isn't finished and the next step is on GitHub (the server picks installation or authorization).
 * `auto` goes there at once, so one "Connect GitHub" covers authorizing and installing.
 */
function NextStep({
  title,
  label,
  returnTo,
  account,
  auto,
  children,
}: {
  title: string
  label: string
  returnTo: string
  /** The connected account this finishes; none: another one is connected. */
  account?: string
  auto: boolean
  children: ReactNode
}) {
  const connect = useGitHubConnect(returnTo)
  const { mutate } = connect
  // Once: a second start would replace the state the first one is leaving with.
  const left = useRef(false)
  useEffect(() => {
    if (!auto || left.current) return
    left.current = true
    mutate(account)
  }, [auto, account, mutate])
  const leaving = connect.isPending || connect.isSuccess
  return (
    <>
      <Outcome icon={<GithubLogoIcon className="size-8 text-white" weight="fill" />} title={title}>
        {children}
      </Outcome>
      {connect.isError && (
        <p className="text-sm text-white">
          <ErrorMessage error={connect.error} />
        </p>
      )}
      <Button
        size="lg"
        className={brandPrimary}
        disabled={leaving}
        onClick={() => {
          left.current = true
          mutate(account)
        }}
      >
        {leaving ? "Opening GitHub…" : label}
      </Button>
    </>
  )
}

/** Connected, but the Paperboat app isn't on the account: its installation (with the repository choice) is next. */
function InstallApp({ account, returnTo, auto }: { account: GitHubAccount; returnTo: string; auto: boolean }) {
  return (
    <NextStep
      title="Install the Paperboat app"
      label="Install on GitHub"
      returnTo={returnTo}
      account={account.id}
      auto={auto}
    >
      Install it on <span className="font-medium text-white">{account.login}</span> to finish connecting GitHub.
    </NextStep>
  )
}

/**
 * GitHub's installation page can send the browser back without a sign-in code: an owner still has to approve, or
 * one more round through GitHub finishes. That round starts by itself only for an account already connected here,
 * so a link to this page can't connect one.
 */
function InstallReturn({ requested }: { requested: boolean }) {
  const status = useQuery({ ...githubStatusQuery, enabled: !requested })
  if (requested)
    return (
      <Outcome icon={<GithubLogoIcon className="size-8 text-white" weight="fill" />} title="Installation requested">
        An owner of that GitHub account has to approve the Paperboat app. Then connect GitHub again.
      </Outcome>
    )
  if (status.isPending) return <CircleNotchIcon className="mx-auto size-5 animate-spin text-white/75" />
  const accounts = status.data?.accounts ?? []
  // The account this tab left to install the app on, else the one connected last.
  const account = accounts.find((each) => each.id === startedConnect()?.account) ?? accounts.at(-1)
  // Still missing, so it was installed on another account: stay here instead of leaving again by itself.
  if (account?.install_required) return <InstallApp account={account} returnTo="/config" auto={false} />
  return (
    <NextStep
      title="Finish connecting GitHub"
      label="Connect GitHub"
      returnTo="/config"
      account={account?.id}
      auto={Boolean(account)}
    >
      Paperboat finishes this with GitHub.
    </NextStep>
  )
}

/**
 * Where GitHub returns a connect started here or by `pb` (/github/callback?code=…&state=…, sent here
 * by the server's registered callback). The exchange is finished through the console, with its
 * session; the result shows here with the way back to where it started. A connect without
 * `return_to` came from `pb`.
 */
export function GitHubCallback() {
  const params = useSearchParams()
  const code = params.get("code") ?? ""
  const state = params.get("state") ?? ""
  const declined = params.get("error")
  const setup = params.get("setup_action")
  // Back from the App's installation page without a usable sign-in code: nothing failed, connecting isn't finished.
  const installed = !(code && state) && !declined && Boolean(setup)
  const finish = useQuery({
    ...githubCallbackQuery(declined ? "" : code, state),
    // A declined connect is reported too (without a code), so a waiting `pb` hears of it.
    enabled: Boolean(state && (code || declined)),
  })
  const errorCode =
    declined ?? (finish.error instanceof ApiError ? finish.error.code : finish.error ? "provider_unavailable" : "")
  const account = finish.data?.accounts.find((each) => each.id === finish.data.connected_account_id)
  const returnTo = safeReturnPath(finish.data?.return_to) ?? "/config"
  const me = useApiQuery(meQuery)
  // Connected for a team's repository: that one goes on by itself.
  const target = account && !account.install_required ? teamReconnect(finish.data?.return_to, me.data?.id) : undefined
  const team = useQuery(teamReconnectQuery(target))
  const goingOn = Boolean(finish.data?.return_to?.includes("repository=")) && (me.isPending || team.isLoading)
  return (
    <BrandScreen>
      <div
        className="flex flex-col items-center gap-6"
        data-github-callback={finish.data ? "connected" : errorCode ? "error" : "pending"}
      >
        {account?.install_required ? (
          // Coming back from an installation (setup_action) it is still missing, so it was put elsewhere: no loop.
          <InstallApp account={account} returnTo={returnTo} auto={!setup} />
        ) : goingOn ? (
          <CircleNotchIcon className="mx-auto size-5 animate-spin text-white/75" />
        ) : finish.data ? (
          <Connected login={account?.login} byPb={!finish.data.return_to} team={team.data} />
        ) : installed ? (
          <InstallReturn requested={setup === "request"} />
        ) : errorCode || !code || !state ? (
          <Outcome icon={<XCircleIcon className="size-8 text-white" />} title="GitHub not connected">
            {githubErrors[errorCode] ?? (finish.error?.message || "GitHub didn’t send the connection back.")} Try again
            from Config sync, or run the pb command again.
            <ErrorReference error={finish.error} />
          </Outcome>
        ) : (
          <CircleNotchIcon className="mx-auto size-5 animate-spin text-white/75" />
        )}
        {((finish.data && !goingOn) || errorCode || !code || !state) && (
          <Button size="lg" className={brandPrimary} nativeButton={false} render={<a href={returnTo} />}>
            Back to Config sync
          </Button>
        )}
      </div>
    </BrandScreen>
  )
}
