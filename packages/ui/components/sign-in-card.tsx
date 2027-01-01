import { Logo } from "@/components/logo"
import { Skeleton } from "@/components/ui/skeleton"
import { cn } from "@/lib/utils"

/**
 * A page of the sign-in flow: a card with the brand bar on top. styles/globals.css (.sign-in-page) gives it the look of a
 * self-hosted server or of our own cloud's admin panel, before the first paint. `admin` marks the panel's; `wide` gives
 * room to steps with values to copy.
 */
export function SignInCard({
  title,
  admin,
  wide,
  children,
}: {
  title: string
  admin?: boolean
  wide?: boolean
  children: React.ReactNode
}) {
  return (
    <main className="brand-bar sign-in-page min-h-svh">
      {/* .brand-bar makes its children position: relative (for its lines), so the layers live in one. */}
      <div className="flex min-h-svh items-center justify-center px-4 py-10">
        <div
          className={cn(
            "sign-in-card w-full overflow-hidden rounded-xl bg-card text-card-foreground",
            wide ? "max-w-xl" : "max-w-sm",
          )}
        >
          <div data-slot="sign-in-bar" className="brand-bar text-white">
            <div className="flex h-12 items-center gap-3 px-5">
              <Logo className="h-[18px]" />
              <span className="font-heading text-[18px] leading-none font-medium tracking-[-0.025em]">paperboat</span>
              {admin && (
                <span className="ml-auto rounded-md border border-current/45 px-2 py-1 text-xs leading-none font-medium">
                  Admin
                </span>
              )}
            </div>
          </div>
          <div className="flex flex-col gap-4 p-5">
            <h1 className="truncate font-heading text-xl font-semibold tracking-tight" title={title}>
              {title}
            </h1>
            {children}
          </div>
        </div>
      </div>
    </main>
  )
}

/** The fields of the sign-in page while they load. */
export function SignInSkeleton() {
  return (
    <div className="flex flex-col gap-4">
      <Skeleton className="h-7 w-full" />
      <Skeleton className="h-7 w-full" />
      <Skeleton className="h-8 w-full" />
    </div>
  )
}
