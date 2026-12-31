import { Suspense } from "react"
import { MachineShell, MachineSkeleton } from "@/components/machine-shell"
import { MachineTabView } from "@/components/machine-tab-view"
import { MachineCrumbSkeleton } from "@/components/machine-picker"
import { CrumbLink, PageHeader } from "@/components/page-header"
import { WorkspaceFromLink } from "@/components/usage/workspace-from-link"
import { WithSession } from "@/components/with-session"
import { ShellScope } from "@/lib/use-shell-state"
import { queryKeys } from "@/lib/query-keys"
import { readGeneration, readMachine } from "@/lib/server/prefetch"

export default function MachineLayout({ params, children }: LayoutProps<"/machines/[machineId]">) {
  return (
    <>
      {/* Outside the machine: in another workspace there is none to show until this has switched. */}
      <Suspense>
        <WorkspaceFromLink />
      </Suspense>
      <Suspense fallback={<MachineFallback />}>
        <Machine params={params}>{children}</Machine>
      </Suspense>
    </>
  )
}

async function Machine({ params, children }: Pick<LayoutProps<"/machines/[machineId]">, "params" | "children">) {
  const { machineId } = await params
  // Read on the server, the machine's header and tabs are in the first HTML.
  // The workspace's tags decide whether the header offers "Edit tags"; read together so it doesn't pop in.
  const reads = (workspace: string) => [
    readMachine(machineId),
    readGeneration,
    { key: queryKeys.tags(workspace), path: `workspaces/${encodeURIComponent(workspace)}/tags` },
  ]
  return (
    <WithSession reads={reads}>
      <MachineShell key={machineId} machineId={machineId}>
        {children}
      </MachineShell>
    </WithSession>
  )
}

/** The prerendered shell: the machine page's header, tabs and open tab before the machine id is known. */
function MachineFallback() {
  return (
    <ShellScope>
      <PageHeader>
        <CrumbLink href="/">Machines</CrumbLink>
        <MachineCrumbSkeleton />
      </PageHeader>
      <MachineSkeleton>
        <MachineTabView />
      </MachineSkeleton>
    </ShellScope>
  )
}
