"use client"

import { Skeleton } from "@/components/ui/skeleton"
import { MachineTags } from "@/components/machine-tags"
import { LaptopIcon, PlusIcon, ShareNetworkIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useParams, usePathname, useRouter, useSelectedLayoutSegment } from "next/navigation"
import { createContext, useContext } from "react"
import { ApiError, meQuery, useApiQuery, useMachine, type Machine } from "@/lib/api"
import { isPhone } from "@/lib/phones"
import { reachLabel } from "@/lib/machine-reach"
import { useRemember } from "@/lib/recents"
import { machineTabs } from "@/lib/sections"
import { useWorkspaceId } from "@/lib/workspace"
import { LoadError } from "@/components/load-error"
import { MachineAddressStack } from "@/components/machine-address"
import { MachinePicker } from "@/components/machine-picker"
import { MachineTitle } from "@/components/machine-identity"
import { ShareMachineDialog, useReadTeams } from "@/components/share-machine-dialog"
import { CrumbLink, PageHeader } from "@/components/page-header"
import { LoadingPhone, PhonePage, usePhoneBefore } from "@/components/phone-page"
import { PageTabs } from "@/components/page-tabs"
import { NewTerminalButton } from "@/components/terminal/new-terminal"
import { Button } from "@/components/button"
import { Empty, EmptyContent, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { useShellState } from "@/lib/use-shell-state"
import { PageTitle } from "@/components/page-main"
import { TextSkeleton } from "@/components/skeletons"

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
                  : "We couldn’t find that machine. Check the name or ask its owner to share it with you."}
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
          <div className={buttonRow}>
            {personalOwner && (
              <Button
                variant="outline"
                size="lg"
                onPointerEnter={readTeams}
                onFocus={readTeams}
                onClick={() => setSharing(true)}
              >
                <ShareNetworkIcon data-icon="inline-start" />
                Share
              </Button>
            )}
            <NewTerminalButton machine={machine} />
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
  return (
    <PageTabs
      label="Machine"
      value={tab}
      tabs={machineTabs.map(({ slug, title }) => ({
        id: slug,
        title,
        href: base && (slug ? `${base}/${slug}` : base),
      }))}
    />
  )
}

/** On a phone New terminal comes first, on a line of its own: it stays where it is when Share turns out not to be there. */
const buttonRow = "flex gap-4 max-sm:w-full max-sm:flex-row-reverse max-sm:justify-end"

/**
 * The loaded header's title and New terminal (always there;
 * Share, for owners, sits left of it) over the real tabs.
 */
export function MachineSkeleton({ machineId, children }: { machineId?: string; children: React.ReactNode }) {
  // The open tab comes from the route, so the prerendered shell knows it before the machine id.
  const tab = useSelectedLayoutSegment() ?? ""
  // The tab draws its own loading state: its lists only need the machine's id (and read the rest
  // defensively); Overview checks useMachineLoading.
  const personal = useWorkspaceId() === "personal"
  // A machine the list already has shows its name at once, so the list row's name moves into it.
  const routeId = useParams<{ machineId?: string }>().machineId
  const id = machineId ?? routeId
  const known = useMachine(id).data
  const alias = known?.alias
  // The address's id where there is one, so that what a tab asks is about this machine: of a stand-in the server knows
  // nothing, which reads as an empty list. The prerendered shell has only the stand-in, for the machine-scoped columns.
  const loading = known ?? ({ id: id ?? pendingMachine, alias: "", tags: [] } as unknown as Machine)
  const phone = usePhoneBefore()
  // One the list already has opens as its own page: these two have none of the buttons and tabs below.
  if (known && isPhone(known)) return <PhonePage phone={known} />
  if (known?.reach) return <ReachPage machine={known} reach={known.reach} />
  if (!known && phone) return <LoadingPhone />
  return (
    <>
      <div className="mx-auto flex w-full max-w-6xl flex-col gap-6 px-4 pt-6 md:px-8 md:pt-8">
        <div className="flex flex-wrap items-start gap-4">
          <div className="flex min-w-0 flex-1 basis-60 flex-col gap-2">
            <div className="flex min-w-0 items-center gap-1">
              <Skeleton className="mr-1 size-6 shrink-0" />
              {alias ? <PageTitle>{alias}</PageTitle> : <TextSkeleton line="text-2xl" className="w-48" />}
            </div>
            <TextSkeleton className="w-16" />
          </div>
          <div className={buttonRow}>
            {/* Share is there for your own machines in Personal, the usual case. */}
            {personal && (
              <Button variant="outline" size="lg" disabled aria-hidden>
                <ShareNetworkIcon data-icon="inline-start" />
                Share
              </Button>
            )}
            <Button size="lg" disabled aria-hidden>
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
