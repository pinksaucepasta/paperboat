import type { Metadata } from "next"
import { queryKeys } from "@/lib/query-keys"
import { TunnelPage } from "@/components/tunnels/tunnel-page"
import { WithSession } from "@/components/with-session"
import { Part } from "@/components/part"

export const metadata: Metadata = { title: "Tunnel" }

export default function Page({ params }: PageProps<"/tunnels/[id]">) {
  return (
    <Part fallback={<TunnelPage />}>
      <Tunnel params={params} />
    </Part>
  )
}

async function Tunnel({ params }: Pick<PageProps<"/tunnels/[id]">, "params">) {
  const { id } = await params
  const path = `tunnels/${encodeURIComponent(id)}`
  // Read on the server, so the page is in the first HTML instead of placeholders that it then pushes down.
  const reads = () => [
    { key: queryKeys.tunnel(id), path },
    {
      key: queryKeys.tunnelRoutes(id),
      path: `${path}/routes?limit=200`,
      // As routesQuery keeps them; a list longer than one page is left to the browser.
      select: (data: Record<string, unknown>) => {
        const page = data as { items: { desired_state: string }[]; next_cursor?: string }
        return page.next_cursor ? undefined : page.items.filter((route) => route.desired_state !== "deleted")
      },
    },
  ]
  return (
    <WithSession reads={reads}>
      <TunnelPage id={id} />
    </WithSession>
  )
}
