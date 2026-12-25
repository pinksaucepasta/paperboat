/** An amount in a currency's smallest unit ("usd", 123456 -> "$1,234.56", 800 -> "$8"; yen have no minor unit). */
export function formatMoney(minor: number, currency: string): string {
  const format = new Intl.NumberFormat("en", {
    style: "currency",
    currency: currency.toUpperCase(),
    trailingZeroDisplay: "stripIfInteger",
  })
  const digits = format.resolvedOptions().maximumFractionDigits ?? 2
  return format.format(minor / 10 ** digits)
}
