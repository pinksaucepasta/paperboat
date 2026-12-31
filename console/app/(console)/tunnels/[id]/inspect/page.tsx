import type { Metadata } from "next"
import { Suspense } from "react"
import { InspectorPage } from "@/components/tunnels/inspector-page"

export const metadata: Metadata = { title: "Requests" }

export default function Page({ params }: PageProps<"/tunnels/[id]/inspect">) {
  return (
    <Suspense fallback={<InspectorPage />}>
      <Inspect params={params} />
    </Suspense>
  )
}

async function Inspect({ params }: Pick<PageProps<"/tunnels/[id]/inspect">, "params">) {
  const { id } = await params
  return <InspectorPage id={id} />
}
