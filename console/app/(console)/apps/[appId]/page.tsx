import type { Metadata } from "next"
import { Suspense } from "react"
import { AppPage } from "@/components/app-page"

export const metadata: Metadata = { title: "Device" }

export default function Page({ params }: PageProps<"/apps/[appId]">) {
  return (
    <Suspense>
      <Device params={params} />
    </Suspense>
  )
}

async function Device({ params }: Pick<PageProps<"/apps/[appId]">, "params">) {
  const { appId } = await params
  return <AppPage id={appId} />
}
