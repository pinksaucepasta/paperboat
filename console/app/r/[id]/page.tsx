import type { Metadata } from "next"
import { Suspense } from "react"
import { SharedRecordingPage } from "@/components/recordings/shared-recording"

/** A shared recording. Outside the console's layouts: no account, no analytics. */
export const metadata: Metadata = { title: "Shared recording", robots: { index: false, follow: false } }

export default function Page({ params }: PageProps<"/r/[id]">) {
  return (
    <Suspense>
      <Shared params={params} />
    </Suspense>
  )
}

async function Shared({ params }: Pick<PageProps<"/r/[id]">, "params">) {
  const { id } = await params
  return <SharedRecordingPage share={id} />
}
