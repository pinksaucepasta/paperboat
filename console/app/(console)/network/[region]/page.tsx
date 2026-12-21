import type { Metadata } from "next"
import { Suspense } from "react"
import { RegionPage } from "@/components/network/region-page"

export const metadata: Metadata = { title: "Region" }

export default function Page({ params }: PageProps<"/network/[region]">) {
  return (
    <Suspense>
      <Region params={params} />
    </Suspense>
  )
}

async function Region({ params }: Pick<PageProps<"/network/[region]">, "params">) {
  const { region } = await params
  return <RegionPage id={region} />
}
