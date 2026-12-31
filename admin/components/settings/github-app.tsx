"use client"

import { ArrowSquareOutIcon } from "@phosphor-icons/react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useRouter, useSearchParams } from "next/navigation"
import { useEffect, useRef, useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Button } from "@/components/button"
import { ErrorBlock } from "@/components/error-block"
import { ErrorMessage } from "@/components/error-reference"
import { Facts, FactSkeleton, Page, Panel } from "@/components/page"
import { Skeleton } from "@/components/ui/skeleton"
import { act, operatorAction, useApiQuery, type Data } from "@/lib/api"
import { useCount } from "@/lib/last-count"

type App = Data<"/v1/admin/settings/github">
type Setup = { url: string; manifest: string }

const target = "github-app"
const section = "/settings?tab=github"
/** The manifest on its way to the page that may post it to GitHub (proxy.ts). */
const kept = "github-app-setup"

/** Who has to connect again when the app comes or goes, or nothing when nobody has connected. */
function again({ people, teams }: App) {
  const who = [
    people > 0 && `${people} ${people === 1 ? "person" : "people"}`,
    teams > 0 && `${teams} ${teams === 1 ? "team" : "teams"}`,
  ].filter(Boolean)
  return who.length > 0
    ? `${who.join(" and ")} connected GitHub already. Their config sync stops until they connect again.`
    : undefined
}

/** The GitHub App of this server, made on GitHub from here. */
export function GitHubApp() {
  const query = useApiQuery<App>(["github-app"], "/v1/admin/settings/github")
  const [removing, setRemoving] = useState(false)
  const make = useMutation({
    mutationFn: () => act<Setup>("POST", "/v1/admin/settings/github/setups", target),
    onSuccess: (setup) => {
      sessionStorage.setItem(kept, JSON.stringify(setup))
      // A whole page load: only that page's policy lets a form go to GitHub.
      window.location.assign("/settings/github")
    },
  })
  const app = query.data
  const source = useCount("github", app && { none: 0, panel: 1, file: 2 }[app.source])
  return (
    <Panel
      title="GitHub App"
      action={
        // Most have none yet, until this browser has seen one.
        source === 0 ? (
          <Button size="lg" disabled={!app || make.isPending} onClick={() => make.mutate()}>
            Make GitHub App
          </Button>
        ) : (
          source === 1 && (
            <Button size="lg" variant="outline" disabled={!app} onClick={() => setRemoving(true)}>
              Remove
            </Button>
          )
        )
      }
    >
      <p className="text-sm text-muted-foreground">
        With an app, people sign in to GitHub and pick a repository for config sync, instead of pasting an access token.
      </p>
      {make.isError && (
        <div role="alert" className="text-sm text-destructive">
          <ErrorMessage error={make.error} />
        </div>
      )}
      {query.isError && !app ? (
        <ErrorBlock what="the GitHub App" error={query.error} retry={() => query.refetch()} />
      ) : (
        <Facts
          single
          rows={[
            [
              "App",
              !app ? (
                <FactSkeleton key="app" className="w-56" />
              ) : app.source === "panel" ? (
                <a
                  key="app"
                  href={app.url}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex items-center gap-1.5 underline-offset-4 hover:underline"
                >
                  {app.name}
                  <ArrowSquareOutIcon className="size-4" />
                </a>
              ) : app.source === "file" ? (
                "Set in the settings file"
              ) : (
                "None. People paste an access token."
              ),
            ],
          ]}
        />
      )}
      {app && removing && (
        <ActionDialog
          open
          onOpenChange={setRemoving}
          title={`Remove ${app.name}?`}
          description="Everybody then connects GitHub with an access token again. The app stays on GitHub until you delete it there."
          target={target}
          destructive
          submitLabel="Remove"
          pendingLabel="Removing…"
          run={(h) => operatorAction("DELETE", "/v1/admin/settings/github/app", h)}
        >
          {again(app) && <p className="text-sm">{again(app)}</p>}
        </ActionDialog>
      )}
    </Panel>
  )
}

/** The page between the panel and GitHub: it sends the browser there, and takes the code GitHub sends back. */
export function GitHubTrip() {
  const params = useSearchParams()
  const router = useRouter()
  const client = useQueryClient()
  const form = useRef<HTMLFormElement>(null)
  const code = params.get("code")
  const state = params.get("state")
  const [lost, setLost] = useState(false)
  useEffect(() => {
    if (code) return
    const setup = sessionStorage.getItem(kept)
    sessionStorage.removeItem(kept)
    if (!setup || !form.current) return setLost(true)
    const { url, manifest } = JSON.parse(setup) as Setup
    form.current.action = url
    ;(form.current.elements.namedItem("manifest") as HTMLInputElement).value = manifest
    form.current.submit()
  }, [code])
  // A query, so that the code is handed over once however often this draws.
  const finish = useQuery({
    queryKey: ["github-app-return", state],
    queryFn: async () => {
      await act("POST", "/v1/admin/settings/github/app", target, { code, state })
      await client.invalidateQueries({ queryKey: ["github-app"] })
      router.replace(section)
      return null
    },
    enabled: Boolean(code && state),
    staleTime: Infinity,
    gcTime: Infinity,
    retry: false,
  })
  return (
    <Page title="GitHub App" parent={{ href: section, title: "Settings" }}>
      {lost || finish.isError || (code && !state) ? (
        <div role="alert" className="flex flex-col items-start gap-4 text-sm">
          {finish.error ? <ErrorMessage error={finish.error} /> : <p>Start again from the settings.</p>}
          <Button size="lg" variant="outline" nativeButton={false} render={<Link href={section} />}>
            Back to settings
          </Button>
        </div>
      ) : (
        <Skeleton className="h-11 w-full" />
      )}
      <form ref={form} method="post" hidden>
        <input type="hidden" name="manifest" />
      </form>
    </Page>
  )
}
