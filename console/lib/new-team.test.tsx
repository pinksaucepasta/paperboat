import { expect, test } from "bun:test"
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderToStaticMarkup } from "react-dom/server"
import { meQuery, ServerQueries } from "@/lib/api"
import { NewTeam } from "@/components/team/team-page"

test("who may not make a team on their server is told whom to ask, and gets no form", () => {
  const client = new QueryClient()
  client.setQueryData(meQuery.queryKey, { may_create_team: false } as never)
  const html = renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <ServerQueries value={new Set([hashKey(meQuery.queryKey)])}>
        <NewTeam onCancel={() => {}} />
      </ServerQueries>
    </QueryClientProvider>,
  )
  expect(html).toContain("Only an admin of this server can make a team.")
  expect(html).not.toContain("<input")
})
