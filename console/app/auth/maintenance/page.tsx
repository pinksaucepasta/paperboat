import type { Metadata } from "next"
import { redirect } from "next/navigation"
import { Suspense } from "react"
import { BrandScreen } from "@/components/brand-screen"
import { MaintenanceFound } from "@/components/maintenance"
import { maintenanceFrom } from "@/lib/maintenance"
import { safeReturnPath } from "@/lib/return-path"
import { controlPlaneFetch } from "@/lib/server/control-plane"

export const metadata: Metadata = { title: "Maintenance" }

/** Where a sign-in goes that the server refused because of maintenance; it goes on by itself when that is over. */
export default function Page({ searchParams }: PageProps<"/auth/maintenance">) {
  return (
    <BrandScreen>
      <Suspense>
        <Wait searchParams={searchParams} />
      </Suspense>
    </BrandScreen>
  )
}

async function Wait({ searchParams }: Pick<PageProps<"/auth/maintenance">, "searchParams">) {
  const returnTo = safeReturnPath([(await searchParams).return_to].flat()[0])
  const signIn = returnTo ? `/auth/sign-in?return_to=${encodeURIComponent(returnTo)}` : "/auth/sign-in"
  const response = await controlPlaneFetch("/v1/client-configuration").catch(() => undefined)
  const maintenance = response && (await maintenanceFrom(response))
  if (!maintenance) redirect(signIn)
  return <MaintenanceFound maintenance={maintenance} next={signIn} />
}
