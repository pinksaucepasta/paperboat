import type { Metadata } from "next"
import { AccountLink } from "@/components/accounts/one-time-link"

export const metadata: Metadata = { title: "One-time link", referrer: "no-referrer" }

export default function LinkPage() {
  return <AccountLink />
}
