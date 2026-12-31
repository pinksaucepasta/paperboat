import type { Metadata } from "next"
import { NotFound } from "@/components/not-found"

export const metadata: Metadata = { title: "Page not found" }

export default function NotFoundPage() {
  return <NotFound back="Back to overview" />
}
