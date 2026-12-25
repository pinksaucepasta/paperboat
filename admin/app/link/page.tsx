import { AdminLink } from "@/components/arrivals"

export const metadata = { title: "One-time link", referrer: "no-referrer" as const }

export default function LinkPage() {
  return (
    <div className="flex min-h-svh items-center justify-center p-6">
      <AdminLink />
    </div>
  )
}
