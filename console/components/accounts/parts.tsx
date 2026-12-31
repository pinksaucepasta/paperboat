import { BrandScreen } from "@/components/brand-screen"

/** A question to somebody signed in (connect an agent): its title and form on a card, on the brand screen. */
export function AccountCard({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <BrandScreen home={false}>
      <div className="flex w-full max-w-sm flex-col gap-4 self-center rounded-xl bg-background p-6 text-foreground shadow-lg">
        <h1 className="truncate font-heading text-xl font-semibold tracking-tight" title={title}>
          {title}
        </h1>
        {children}
      </div>
    </BrandScreen>
  )
}
