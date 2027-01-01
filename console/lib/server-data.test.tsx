import { expect, test } from "bun:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderToStaticMarkup } from "react-dom/server"
import { ServerData } from "@/components/server-data"

// A page whose scripts take long must not stay empty: what the server sent shows after a moment without them.
test("the server's page is hidden only for a moment before the browser has drawn it", () => {
  const html = renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <ServerData state={{ queries: [], mutations: [] }} late={[]} workspace="personal">
        <p>page</p>
      </ServerData>
    </QueryClientProvider>,
  )
  expect(html).toContain("animate-[shell-reveal_0s_linear_2s_both]")
  expect(html).not.toContain("invisible")
})
