import { expect, test } from "bun:test"
import { QueryClient } from "@tanstack/react-query"
import { clientConfigQuery, type ClientConfiguration } from "@/lib/api"

test("an open tab learns what an admin turned on", async () => {
  const client = new QueryClient()
  const config = (features: string[]) => ({ features }) as unknown as ClientConfiguration
  const read = () => client.fetchQuery({ ...clientConfigQuery, queryFn: async () => config(["mail"]) })
  client.setQueryData(clientConfigQuery.queryKey, config([]))
  expect((await read()).features).toEqual([])
  client.setQueryData(clientConfigQuery.queryKey, config([]), { updatedAt: Date.now() - 2 * 60_000 })
  expect((await read()).features).toEqual(["mail"])
})
