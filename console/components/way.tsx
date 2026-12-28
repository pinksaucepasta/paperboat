import { ArrowDownIcon, ArrowUpIcon } from "@phosphor-icons/react"

/** Which way an amount of traffic went: an arrow that says its word to a screen reader and on hover. */
export function Way({ up, label }: { up?: boolean; label: string }) {
  const Arrow = up ? ArrowUpIcon : ArrowDownIcon
  return <Arrow role="img" aria-label={label} alt={label} className="inline size-3.5 shrink-0" />
}
