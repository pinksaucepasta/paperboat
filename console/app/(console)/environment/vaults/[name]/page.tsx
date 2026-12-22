import type { Metadata } from "next"
import { Suspense } from "react"
import { VaultPage } from "@/components/environment/env-vaults"

export const metadata: Metadata = { title: "Vault" }

export default function Page({ params }: PageProps<"/environment/vaults/[name]">) {
  return (
    <Suspense fallback={<VaultPage />}>
      <Vault params={params} />
    </Suspense>
  )
}

async function Vault({ params }: Pick<PageProps<"/environment/vaults/[name]">, "params">) {
  const { name } = await params
  return <VaultPage name={name} />
}
