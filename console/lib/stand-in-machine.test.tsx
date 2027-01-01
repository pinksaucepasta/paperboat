import { expect, test } from "bun:test"
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { PathParamsContext } from "next/dist/shared/lib/hooks-client-context.shared-runtime"
import { renderToStaticMarkup } from "react-dom/server"
import { ServerQueries, workspacesQuery } from "@/lib/api"
import { configStatusQuery } from "@/lib/config-sync"
import { ConfigSync } from "@/components/config/config-sync"
import { MachineSkeleton, pendingMachine, useCurrentMachine } from "@/components/machine-shell"

const Tab = () => <ConfigSync machine={useCurrentMachine()} />

test("that the server knows no stand-in machine does not say that the machine syncs no config", () => {
  const client = new QueryClient()
  const status = configStatusQuery({ workspace: "personal", q: "", machine: pendingMachine, page: 1 })
  client.setQueryData(workspacesQuery.queryKey, [{ id: "personal", kind: "personal" }] as never)
  client.setQueryData(status.queryKey, { items: [], total: 0, page: 1 } as never)
  const html = renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <PathParamsContext value={{}}>
        <ServerQueries value={new Set([workspacesQuery.queryKey, status.queryKey].map((key) => hashKey(key)))}>
          <MachineSkeleton>
            <Tab />
          </MachineSkeleton>
        </ServerQueries>
      </PathParamsContext>
    </QueryClientProvider>,
  )
  // Not known yet: the page's placeholder is there too, and a script picks the one it was the last time.
  expect(html).toContain("Files synced")
})
