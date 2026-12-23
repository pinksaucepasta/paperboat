/** How long ago: "5 min", "3 h" under a day, "12 days" from a day on. "" until the clock is known (`now` is 0). */
export function formatUnseen(iso: string, now: number): string {
  if (!now) return ""
  const minutes = Math.max(0, Math.floor((now - new Date(iso).getTime()) / 60_000))
  if (minutes < 60) return `${minutes} min`
  if (minutes < 1440) return `${Math.floor(minutes / 60)} h`
  const days = Math.floor(minutes / 1440)
  return `${days} ${days === 1 ? "day" : "days"}`
}

/** A region code as a place name: `in-mumbai` → Mumbai, `us-east` → Us East. */
export function placeName(region: string): string {
  const parts = region.toLowerCase().split(/[-_]/).filter(Boolean)
  // A country prefix goes, unless what remains is only a direction ("us-east" stays "Us East").
  const compass = /^(north|south|east|west|central)$/
  if (parts.length > 1 && /^[a-z]{2}$/.test(parts[0]) && !(parts.length === 2 && compass.test(parts[1]))) parts.shift()
  if (parts.length > 1 && /^\d+$/.test(parts[parts.length - 1])) parts.pop()
  return parts.map((part) => part.charAt(0).toUpperCase() + part.slice(1)).join(" ") || region
}

/** An amount in a currency's smallest unit ("usd", 123456 -> "$1,234.56"; yen have no minor unit). */
export function formatMoney(minor: number, currency: string): string {
  const format = new Intl.NumberFormat("en", { style: "currency", currency: currency.toUpperCase() })
  const digits = format.resolvedOptions().maximumFractionDigits ?? 2
  return format.format(minor / 10 ** digits)
}
