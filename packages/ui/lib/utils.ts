import { Children, type ReactNode } from "react"

export { cn } from "cn"

/** The words of an element made of text alone, for the hover of a line that is cut; undefined for anything else. */
export function wholeText(children: ReactNode) {
  const parts = Children.toArray(children)
  return parts.every((part) => typeof part === "string" || typeof part === "number") ? parts.join("") : undefined
}
