import type { Metadata } from "next"
import { Suspense } from "react"
import { queryKeys } from "@/lib/query-keys"
import { AppPage } from "@/components/app-page"
import { WithSession } from "@/components/with-session"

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
  const reads = () => [{ key: queryKeys.app(appId), path: `apps/${encodeURIComponent(appId)}` }]
  return (
    <WithSession reads={reads}>
      <AppPage id={appId} />
    </WithSession>
  )
}
