import { expect, test } from "bun:test"
import { hashKey, QueryClient, QueryClientProvider, type QueryKey } from "@tanstack/react-query"
import { PathParamsContext } from "next/dist/shared/lib/hooks-client-context.shared-runtime"
import type { ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { machineQuery, ServerQueries, workspacesQuery } from "@/lib/api"
import { configStatusQuery } from "@/lib/config-sync"
import { ConfigSync } from "@/components/config/config-sync"
import { MachineSkeleton, useCurrentMachine } from "@/components/machine-shell"

/** A tab of /machines/m1 before the layout knows the machine; `known`: what the browser has already. */
const html = (tab: ReactNode, known: [QueryKey, unknown][] = []) => {
  const client = new QueryClient()
  for (const [key, data] of known) client.setQueryData(key, data)
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <PathParamsContext value={{ machineId: "m1" }}>
        <ServerQueries value={new Set(known.map(([key]) => hashKey(key)))}>
          <MachineSkeleton>{tab}</MachineSkeleton>
        </ServerQueries>
      </PathParamsContext>
    </QueryClientProvider>,
  )
}
const Told = () => {
  const { id, alias } = useCurrentMachine()
  return `tab of ${id} (${alias})`
}

test("a tab is about the address's machine before that one is loaded, and has all of it where a list does", () => {
  expect(html(<Told />)).toContain("tab of m1 ()")
  const homelab = { id: "m1", alias: "homelab", tags: [] }
  expect(html(<Told />, [[machineQuery("m1").queryKey, homelab]])).toContain("tab of m1 (homelab)")
})

test("the form that starts config sync waits for the machine itself", () => {
  const Tab = () => <ConfigSync machine={useCurrentMachine()} />
  const page = html(<Tab />, [
    [workspacesQuery.queryKey, [{ id: "personal", kind: "personal" }]],
    [
      configStatusQuery({ workspace: "personal", q: "", machine: "m1", page: 1 }).queryKey,
      { items: [], total: 0, page: 1 },
    ],
  ])
  // Not known yet: the page's placeholder is there too, and a script picks the one it was the last time.
  expect(page).toContain("Files synced")
})
