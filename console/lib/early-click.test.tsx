import { expect, test } from "bun:test"
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderToString } from "react-dom/server"
import { ServerQueries } from "@/lib/api"
import { configAdoptionQuery } from "@/lib/config-sync"
import { githubStatusQuery } from "@/lib/github"
import { GitHubConnection } from "@/components/config/github-connection"
import { TeamConfigDefaults } from "@/components/config/repositories"
import { Button } from "@/components/ui/button"

/*
 * What a click made as soon as the page shows lands on: the server's HTML, before React has attached
 * any handler. A button that works only through its handler must be disabled there, never silently dead.
 */

/** The opening tag of the button (or link) whose text is `label`. */
function tag(html: string, label: string): string {
  const found = [...html.matchAll(/<(button|a)\b([^>]*)>([\s\S]*?)<\/\1>/g)].find((match) =>
    match[3].replace(/<[^>]*>/g, "").includes(label),
  )
  if (!found) throw new Error(`no button or link reads ${label}`)
  return `<${found[1]}${found[2]}>`
}

const disabled = / disabled=""/

test("Connect GitHub is in the server's HTML, disabled and busy until React attaches its handler", () => {
  const client = new QueryClient()
  client.setQueryData(githubStatusQuery.queryKey, {
    connected: false,
    install_required: false,
    reconnect_required: false,
    config_repo_provisioned: false,
    scopes: [],
    missing_scopes: [],
  })
  // As on /config, where the server prefetched the status, so the real button is there from the first paint.
  const html = renderToString(
    <QueryClientProvider client={client}>
      <ServerQueries value={new Set([hashKey(githubStatusQuery.queryKey)])}>
        <GitHubConnection />
      </ServerQueries>
    </QueryClientProvider>,
  )
  expect(html).toContain('data-github="disconnected"')
  const button = tag(html, "Connect GitHub")
  expect(button).toStartWith("<button")
  expect(button).toMatch(disabled)
  expect(button).toContain('aria-busy="true"')
})

test("every handler button waits the same way, a submit button too; a link works from the start", () => {
  const html = renderToString(
    <form>
      <Button onClick={() => {}}>Act</Button>
      <Button type="submit">Send</Button>
      <Button disabled={false}>Ready</Button>
      <Button nativeButton={false} render={<a href="#billing" />}>
        Upgrade
      </Button>
      <Button render={<a href="#tunnels" />}>Back</Button>
    </form>,
  )
  for (const label of ["Act", "Send", "Ready"]) expect(tag(html, label)).toMatch(disabled)
  for (const label of ["Upgrade", "Back"]) {
    const link = tag(html, label)
    expect(link).toContain("href=")
    expect(link).not.toMatch(disabled)
    expect(link).not.toContain("aria-busy")
  }
})

test("/config in Personal never asks for the team default: its 404 was a console error on every load", () => {
  const client = new QueryClient()
  const html = renderToString(
    <QueryClientProvider client={client}>
      <TeamConfigDefaults />
    </QueryClientProvider>,
  )
  expect(html).toBe("")
  const asked = client.getQueryCache().find({ queryKey: configAdoptionQuery.queryKey })
  expect((asked?.options as { enabled?: boolean } | undefined)?.enabled).toBe(false)
})
