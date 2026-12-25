import { ApiError } from "@/lib/api-error"

/** The provider's own page, as the server names it: only an address a browser can safely follow is taken. */
export function providerPage(url: string): string {
  const target = new URL(url)
  if (target.protocol !== "https:" && target.protocol !== "http:")
    throw new ApiError(502, "invalid_response", "The provider's address is not a web address.")
  return target.toString()
}
