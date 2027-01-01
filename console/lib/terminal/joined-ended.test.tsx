import { afterAll, afterEach, expect, test } from "bun:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { AppRouterContext } from "next/dist/shared/lib/app-router-context.shared-runtime"
import { renderToStaticMarkup } from "react-dom/server"
import { TerminalJoin } from "@/components/terminal/terminal-join"
import { ApiError } from "@/lib/api"
import { browserSessionQuery } from "@/lib/terminal/queries"
import { terminalCloseCodes } from "@/lib/terminal/close-codes"

const kept = new Map<string, string>()
const before = globalThis.sessionStorage
globalThis.sessionStorage = { getItem: (key: string) => kept.get(key) ?? null } as Storage
afterEach(() => kept.clear())
afterAll(() => {
  globalThis.sessionStorage = before
})

/** The page after the server refused this browser, as it refuses every browser without access. */
async function page(withCode: boolean, status = 404) {
  const client = new QueryClient({ defaultOptions: { queries: { retryOnMount: false, staleTime: Infinity } } })
  const refuse = (queryKey: readonly unknown[], error: Error) =>
    client.prefetchQuery({ queryKey, queryFn: () => Promise.reject(error), retry: false })
  await refuse(browserSessionQuery("s").queryKey, new ApiError(status, "terminal_access_required", "x"))
  await refuse(["terminal-join", "me"], new ApiError(401, "unauthenticated", "x"))
  return renderToStaticMarkup(
    <AppRouterContext value={{} as never}>
      <QueryClientProvider client={client}>
        <TerminalJoin id="s" withCode={withCode} />
      </QueryClientProvider>
    </AppRouterContext>,
  )
}

test("a guest who reloads after the end reads that it ended; nobody else learns that there was a terminal", async () => {
  const ended = terminalCloseCodes.access_ended.message
  for (const withCode of [false, true]) {
    expect(await page(withCode)).not.toContain(ended)
    kept.set("pb-terminal-joined:other", "")
    expect(await page(withCode)).not.toContain(ended)
    kept.set("pb-terminal-joined:s", "")
    expect(await page(withCode)).toContain(ended)
    expect(await page(withCode, 503)).not.toContain(ended)
    kept.clear()
  }
})
