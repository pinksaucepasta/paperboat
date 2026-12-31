import { expect, test } from "bun:test"
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderToString } from "react-dom/server"
import { ServerQueries } from "@/lib/api"
import { githubStatusQuery } from "@/lib/github"
import { GitHubConnection } from "@/components/config/github-connection"
import { AppProviders } from "@/components/app-providers"
import { Button } from "@/components/button"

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

test("Connect account is in the server's HTML, disabled and busy until React attaches its handler", () => {
  const client = new QueryClient()
  client.setQueryData(githubStatusQuery.queryKey, {
    accounts: [],
    config_repo_provisioned: false,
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
  const button = tag(html, "Connect account")
  expect(button).toStartWith("<button")
  expect(button).toMatch(disabled)
  expect(button).toContain('aria-busy="true"')
})

test("buttons that are not Button wait too: the server's HTML carries the mark their rule needs", async () => {
  const html = renderToString(
    <AppProviders>
      <button>Search</button>
    </AppProviders>,
  )
  expect(html).toContain("data-waiting")
  const css = await Bun.file(`${import.meta.dir}/../../packages/ui/styles/globals.css`).text()
  expect(css).toContain("body:has([data-waiting]) button")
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
