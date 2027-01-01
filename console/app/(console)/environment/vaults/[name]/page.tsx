import type { Metadata } from "next"
import { VaultPage } from "@/components/environment/env-vaults"
import { Part } from "@/components/part"

export const metadata: Metadata = { title: "Vault" }

export default function Page({ params }: PageProps<"/environment/vaults/[name]">) {
  return (
    <Part fallback={<VaultPage />}>
      <Vault params={params} />
    </Part>
  )
}

async function Vault({ params }: Pick<PageProps<"/environment/vaults/[name]">, "params">) {
  const { name } = await params
  return <VaultPage name={name} />
}
