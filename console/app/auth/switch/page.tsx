import type { Metadata } from "next"
import { Suspense } from "react"
import { SwitchAccount } from "@/components/access-login/access-login"
import { BrandScreen } from "@/components/brand-screen"
import { safeReturnPath } from "@/lib/return-path"

export const metadata: Metadata = { title: "Switching account" }

/** Signs this account out, then the next sign-in returns to `return_to` (a shared recording meant for another address). */
export default function Page({ searchParams }: PageProps<"/auth/switch">) {
  return (
    <BrandScreen>
      <Suspense>
        <Switch searchParams={searchParams} />
      </Suspense>
    </BrandScreen>
  )
}

async function Switch({ searchParams }: Pick<PageProps<"/auth/switch">, "searchParams">) {
  const { return_to } = await searchParams
  return <SwitchAccount returnTo={safeReturnPath([return_to].flat()[0]) ?? "/"} />
}
