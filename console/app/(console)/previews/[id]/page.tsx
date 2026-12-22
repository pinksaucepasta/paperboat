import type { Metadata } from "next"
import { Suspense } from "react"
import { queryKeys } from "@/lib/query-keys"
import { PreviewPage } from "@/components/tunnels/preview-page"
import { WithSession } from "@/components/with-session"

export const metadata: Metadata = { title: "Preview" }

export default function Page({ params }: PageProps<"/previews/[id]">) {
  return (
    <Suspense>
      <Preview params={params} />
    </Suspense>
  )
}

async function Preview({ params }: Pick<PageProps<"/previews/[id]">, "params">) {
  const { id } = await params
  // Read on the server, so the page is in the first HTML instead of placeholders that it then pushes down.
  const reads = () => [{ key: queryKeys.preview(id), path: `previews/${encodeURIComponent(id)}` }]
  return (
    <WithSession reads={reads}>
      <PreviewPage id={id} />
    </WithSession>
  )
}
