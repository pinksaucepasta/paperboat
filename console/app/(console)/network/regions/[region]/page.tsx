import type { Metadata } from "next"
import { Suspense } from "react"
import { RegionPage } from "@/components/network/region-page"

export const metadata: Metadata = { title: "Region" }

export default function Page({ params }: PageProps<"/network/regions/[region]">) {
  return (
    <Suspense fallback={<RegionPage />}>
      <Region params={params} />
    </Suspense>
  )
}

async function Region({ params }: Pick<PageProps<"/network/regions/[region]">, "params">) {
  const { region } = await params
  return <RegionPage id={region} />
}
