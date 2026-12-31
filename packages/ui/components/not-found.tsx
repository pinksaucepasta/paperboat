import Link from "next/link"
import { BrandScreen, brandPrimary } from "@/components/brand-screen"
import { Button } from "@/components/button"

/** Any page that doesn’t exist. */
export function NotFound({ back }: { /** The words of the button to the app's first page. */ back: string }) {
  return (
    <BrandScreen>
      <div className="flex flex-col items-center gap-3 text-center">
        <h1 className="font-heading text-[clamp(1.75rem,4vw,2.5rem)] leading-[1.1] font-semibold tracking-[-0.03em]">
          Page not found
        </h1>
        <p className="text-base text-white/75">Check the address, or go back.</p>
        <Button size="lg" className={`mt-3 ${brandPrimary}`} render={<Link href="/" />} nativeButton={false}>
          {back}
        </Button>
      </div>
    </BrandScreen>
  )
}
