import type { Metadata } from "next"
import { OneTimeLink } from "@/components/accounts/one-time-link"

export const metadata: Metadata = { title: "One-time link", referrer: "no-referrer" }

export default function LinkPage() {
  return <OneTimeLink />
}
