import Link from "next/link"
import { ApiError } from "@/lib/api"

/** Refused for want of a domain (409 `tunnel_domain_required`): the server says what is missing, this is where to add it. */
export const needsDomain = (error: unknown) => error instanceof ApiError && error.code === "tunnel_domain_required"

export function DomainsLink({ error, onClick }: { error: unknown; onClick: () => void }) {
  if (!needsDomain(error)) return null
  return (
    <Link
      href="/network/domains#domains"
      onClick={onClick}
      className="mt-1 block text-foreground underline underline-offset-4"
    >
      Open Domains
    </Link>
  )
}
