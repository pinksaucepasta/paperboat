import { cn, wholeText } from "@/lib/utils"

/** The one content column of every page (DESIGN.md, Pages). */
export function PageMain({ className, children }: { className?: string; children: React.ReactNode }) {
  return <main className={cn("mx-auto w-full max-w-6xl flex-1 px-4 py-6 md:px-8 md:py-8", className)}>{children}</main>
}

/** The name of the object a page is about; pages of a section have none (the breadcrumb names them). */
export function PageTitle({ children }: { children: React.ReactNode }) {
  return (
    <h1 className="min-w-0 truncate font-heading text-2xl font-semibold tracking-tight" title={wholeText(children)}>
      {children}
    </h1>
  )
}
