import type { Metadata } from "next"
import { InspectorPage } from "@/components/tunnels/inspector-page"
import { Part } from "@/components/part"

export const metadata: Metadata = { title: "Requests" }

export default function Page({ params }: PageProps<"/tunnels/[id]/inspect">) {
  return (
    <Part fallback={<InspectorPage />}>
      <Inspect params={params} />
    </Part>
  )
}

async function Inspect({ params }: Pick<PageProps<"/tunnels/[id]/inspect">, "params">) {
  const { id } = await params
  return <InspectorPage id={id} />
}
