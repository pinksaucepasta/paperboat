"use client"

import { LaptopIcon, PlusIcon, ShareNetworkIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useParams, usePathname, useRouter, useSelectedLayoutSegment } from "next/navigation"
import { createContext, useContext } from "react"
import { ApiError, meQuery, readsLogs, useApiQuery, useMachine, useWorkspace, type Machine } from "@/lib/api"
import { isPhone } from "@/lib/phones"
import { reachLabel } from "@/lib/machine-reach"
import { useRemember } from "@/lib/recents"
import { machineTabs } from "@/lib/sections"
import { useWorkspaceId } from "@/lib/workspace"
import { LoadError } from "@/components/load-error"
import { MachineAddressStack } from "@/components/machine-address"
import { MachinePicker } from "@/components/machine-picker"
import { MachineTitle } from "@/components/machine-identity"
import { MachineTags } from "@/components/machine-tags"
import { ShareMachineDialog, useReadTeams } from "@/components/share-machine-dialog"
import { CrumbLink, PageHeader } from "@/components/page-header"
import { PhonePage } from "@/components/phone-page"
import { PageTabs } from "@/components/page-tabs"
import { NewTerminalButton } from "@/components/terminal/new-terminal"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { useShellState } from "@/lib/use-shell-state"

/** The stand-in id a machine's views get in the prerendered shell, which can't know the real one. */
export const pendingMachine = "pending"

const MachineContext = createContext<Machine | null>(null)
// True under MachineSkeleton: the machine is a stand-in, so views draw their loading state.
const MachineLoading = createContext(false)

export function useMachineLoading(): boolean {
  return useContext(MachineLoading)
}

export function useCurrentMachine(): Machine {
  const machine = useContext(MachineContext)
  if (!machine) throw new Error("useCurrentMachine must be used inside MachineShell")
  return machine
}

export function MachineShell({ machineId, children }: { machineId: string; children: React.ReactNode }) {
  const router = useRouter()
  const pathname = usePathname()
  const { data: machine, isPending, isError, error, refetch } = useMachine(machineId)
  const [sharing, setSharing] = useShellState("machine-shell.tsx:sharing", false)
  const readTeams = useReadTeams()
  const me = useApiQuery(meQuery).data
  const personalOwner = useWorkspaceId() === "personal" && Boolean(me) && machine?.owner_account === me?.id

  useRemember(machine && { type: "machine", id: machine.id, name: machine.alias, href: `/machines/${machine.id}` })

  const base = `/machines/${machineId}`
  const tab = pathname.slice(base.length).replace(/^\//, "").split("/")[0] ?? ""
  // Switching machine keeps you on the same tab.
  const switchMachine = (id: string | null) => id && router.push(`/machines/${id}${tab ? `/${tab}` : ""}`)

  const header = (
    <PageHeader>
      <CrumbLink href="/">Machines</CrumbLink>
      <MachinePicker value={machineId} onChange={switchMachine} />
    </PageHeader>
  )

  if (isPending) {
    return (
      <>
        {header}
        <MachineSkeleton machineId={machineId}>{children}</MachineSkeleton>
      </>
    )
  }
  // Removed (410), or never here or no longer shared (404). Any other failure keeps showing what was loaded.
  const gone = error instanceof ApiError && (error.status === 404 || error.status === 410)
  if (gone || !machine) {
    return (
      <>
        {header}
        {gone || !isError ? (
          <Empty className="py-16">
            <EmptyHeader>
              <EmptyMedia variant="icon">
                <LaptopIcon />
              </EmptyMedia>
              <EmptyTitle>
                {gone && error.status === 410
                  ? "This machine was removed"
                  : "This machine doesn’t exist or isn’t shared with you"}
              </EmptyTitle>
            </EmptyHeader>
            <EmptyContent>
              <Button variant="outline" size="lg" nativeButton={false} render={<Link href="/" />}>
                All machines
              </Button>
            </EmptyContent>
          </Empty>
        ) : (
          <LoadError what="this machine" error={error} retry={() => refetch()} className="py-24" />
        )}
      </>
    )
  }

  // A phone hosts nothing, so whatever tab the address names it has one page.
  if (isPhone(machine)) {
    return (
      <>
        {header}
        <PhonePage phone={machine} />
      </>
    )
  }

  if (machine.reach) {
    return (
      <>
        {header}
        <ReachPage machine={machine} reach={machine.reach} />
      </>
    )
  }

  const content = (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto flex w-full max-w-6xl flex-col gap-6 px-4 pt-6 md:px-8 md:pt-8">
        <div className="flex flex-wrap items-start gap-4">
          <div className="flex min-w-0 flex-1 basis-60 flex-col gap-2">
            <MachineTitle machine={machine} />
            <MachineTags machine={machine} />
          </div>
          <div className="flex gap-4">
            {personalOwner && (
              <Button variant="outline" size="lg" onPointerEnter={readTeams} onFocus={readTeams} onClick={() => setSharing(true)}>
                <ShareNetworkIcon data-icon="inline-start" />
                Share
              </Button>
            )}
            <NewTerminalButton machine={machine} variant="secondary" />
          </div>
        </div>
        <MachineTabs base={base} tab={tab} />
      </div>
      <div className="mx-auto w-full max-w-6xl px-4 py-6 md:px-8">{children}</div>
    </div>
  )

  return (
    <MachineContext value={machine}>
      {header}
      <div className="min-h-0 flex-1">{content}</div>
      {personalOwner && <ShareMachineDialog machine={machine} open={sharing} onOpenChange={setSharing} />}
    </MachineContext>
  )
}

/** A machine seen only through a rule for its ports, services or exit node: its name and those, and nothing else to open. */
function ReachPage({ machine, reach }: { machine: Machine; reach: NonNullable<Machine["reach"]> }) {
  return (
    <div className="min-h-0 flex-1 overflow-y-auto">
      <div className="mx-auto flex w-full max-w-6xl flex-col gap-6 px-4 py-6 md:px-8 md:pt-8">
        <MachineTitle machine={machine} />
        <dl className="flex flex-col gap-4 text-sm">
          <div>
            <dt className="text-muted-foreground">You may use</dt>
            <dd>{reachLabel(reach)}</dd>
          </div>
          <div>
            <dt className="text-muted-foreground">Address</dt>
            <dd>
              <MachineAddressStack machine={machine} />
            </dd>
          </div>
        </dl>
      </div>
    </div>
  )
}

/** The machine page's tabs. Without a machine yet (the prerendered shell) they keep their place as labels. */
function MachineTabs({ base, tab }: { base?: string; tab?: string }) {
  const logs = readsLogs(useWorkspace())
  return (
    <PageTabs
      label="Machine"
      value={tab}
      tabs={machineTabs.filter(({ slug }) => logs || slug !== "logs").map(({ slug, title }) => ({
        id: slug,
        title,
        href: base && (slug ? `${base}/${slug}` : base),
      }))}
    />
  )
}

/**
 * The loaded header's title and New terminal (always there;
 * Share, for owners, sits left of it) over the real tabs.
 */
export function MachineSkeleton({ machineId, children }: { machineId?: string; children: React.ReactNode }) {
  // The open tab comes from the route, so the prerendered shell knows it before the machine id.
  const tab = useSelectedLayoutSegment() ?? ""
  // The tab draws its own loading state: its lists only need the machine's id (and read the rest
  // defensively); Overview checks useMachineLoading.
  // Before the id is known (the prerendered shell) a stand-in id still draws the machine-scoped columns.
  const loading = { id: machineId ?? pendingMachine, alias: "", tags: [] } as unknown as Machine
  const personal = useWorkspaceId() === "personal"
  // A machine the list already has shows its name at once, so the list row's name moves into it.
  const routeId = useParams<{ machineId?: string }>().machineId
  const id = machineId ?? routeId
  const known = useMachine(id).data
  const alias = known?.alias
  // One the list already has opens as its own page: these two have none of the buttons and tabs below.
  if (known && isPhone(known)) return <PhonePage phone={known} />
  if (known?.reach) return <ReachPage machine={known} reach={known.reach} />
  return (
    <>
      <div className="mx-auto flex w-full max-w-6xl flex-col gap-6 px-4 pt-6 md:px-8 md:pt-8">
        <div className="flex flex-wrap items-start gap-4">
          <div className="flex min-w-0 flex-1 basis-60 flex-col gap-2">
            {alias ? (
              <h1 className="min-w-0 font-heading text-2xl font-semibold tracking-tight wrap-anywhere">{alias}</h1>
            ) : (
              <Skeleton className="my-1 h-6 w-48" />
            )}
          </div>
          <div className="flex gap-4">
            {/* Share is there for your own machines in Personal, the usual case. */}
            {personal && (
              <Button variant="outline" size="lg" tabIndex={-1} aria-hidden className="pointer-events-none">
                <ShareNetworkIcon data-icon="inline-start" />
                Share
              </Button>
            )}
            <Button variant="secondary" size="lg" tabIndex={-1} aria-hidden className="pointer-events-none">
              <PlusIcon data-icon="inline-start" />
              New terminal
            </Button>
          </div>
        </div>
        <MachineTabs base={machineId && `/machines/${machineId}`} tab={tab} />
      </div>
      <div className="mx-auto w-full max-w-6xl px-4 py-6 md:px-8">
        <MachineContext value={loading}>
          <MachineLoading value>{children}</MachineLoading>
        </MachineContext>
      </div>
    </>
  )
}
