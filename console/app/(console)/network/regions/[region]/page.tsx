import type { Metadata } from "next"
import { RegionPage } from "@/components/network/region-page"
import { Part } from "@/components/part"

export const metadata: Metadata = { title: "Region" }

export default function Page({ params }: PageProps<"/network/regions/[region]">) {
  return (
    <Part fallback={<RegionPage />}>
      <Region params={params} />
    </Part>
  )
}

async function Region({ params }: Pick<PageProps<"/network/regions/[region]">, "params">) {
  const { region } = await params
  return <RegionPage id={region} />
}
