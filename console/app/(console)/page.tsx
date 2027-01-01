import type { Metadata } from "next"
import { machineUrl, type MachineUrl } from "@/lib/machine-tab"
import { prefetchSession, readMachinesPage } from "@/lib/server/prefetch"
import { ShellScope } from "@/lib/use-shell-state"
import { MachineQueryProvider } from "@/components/machine-query"
import { MachineTable, MachineTableShell } from "@/components/machine-table"
import { Crumb, PageHeader } from "@/components/page-header"
import { ServerData } from "@/components/server-data"
import { UsageLimits } from "@/components/usage-limits"
import { Part } from "@/components/part"

export const metadata: Metadata = { title: "Machines" }

function MachinesPage({ initial, shell }: { initial?: MachineUrl; shell?: boolean }) {
  return (
    <>
      <PageHeader>
        <Crumb>Machines</Crumb>
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-8 px-4 py-6 md:px-8 md:py-8">
        <MachineQueryProvider initial={initial}>
          <UsageLimits />
          {shell ? <MachineTableShell /> : <MachineTable />}
        </MachineQueryProvider>
      </main>
    </>
  )
}

async function Prefetched({ searchParams }: Pick<PageProps<"/">, "searchParams">) {
  const [{ state, late, workspace }, params] = await Promise.all([prefetchSession(readMachinesPage), searchParams])
  const search = new URLSearchParams(
    Object.entries(params).flatMap(([key, value]) => [value ?? []].flat().map((one) => [key, one])),
  )
  return (
    <ServerData state={state} late={late} workspace={workspace}>
      <MachinesPage initial={machineUrl(search.toString())} />
    </ServerData>
  )
}

export default function HomePage({ searchParams }: PageProps<"/">) {
  // The shell renders at once; the prefetched page streams into the same response.
  return (
    <Part
      fallback={
        <ShellScope>
          <MachinesPage shell />
        </ShellScope>
      }
    >
      <Prefetched searchParams={searchParams} />
    </Part>
  )
}
