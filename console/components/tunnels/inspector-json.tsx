"use client"

import { useKeptHeight } from "@/components/kept"
import { JsonView } from "react-json-view-lite"

// Triangles drawn by CSS, turned when open; the library's own style sheet isn't used.
const caret =
  "mr-1.5 -ml-3.5 inline-flex size-2 cursor-pointer items-center justify-center rounded-sm outline-none before:border-4 before:border-r-0 before:border-transparent before:border-l-muted-foreground focus-visible:ring-2 focus-visible:ring-ring/50"
const name = "mr-1.5 text-[color-mix(in_oklab,var(--brand)_60%,var(--foreground))]"
const value = "text-[color-mix(in_oklab,var(--warning)_60%,var(--foreground))]"

const style = {
  container: "font-mono text-xs leading-5 break-words whitespace-pre-wrap",
  basicChildStyle: "pl-3.5",
  childFieldsContainer: "m-0 list-none p-0",
  label: name,
  clickableLabel: `${name} cursor-pointer`,
  nullValue: value,
  undefinedValue: value,
  numberValue: value,
  booleanValue: value,
  otherValue: value,
  stringValue: "text-[color-mix(in_oklab,var(--success)_60%,var(--foreground))]",
  punctuation: "text-muted-foreground",
  expandIcon: caret,
  collapseIcon: `${caret} before:rotate-90`,
  collapsedContent: "cursor-pointer px-1 text-muted-foreground before:content-['…']",
  quotesForFieldNames: true,
  stringifyStringValues: true,
  ariaLables: { collapseJson: "Fold", expandJson: "Unfold" },
}

/** A long list starts folded: the first look at a body draws a few hundred lines at most. */
const shouldExpand = (level: number, node: unknown) =>
  level === 0 || (level < 6 && Object.keys(node as object).length <= 50)

/** JSON as a tree to fold; its text is only ever text. Arrow keys move and fold. */
export default function JsonTree({ data, label }: { data: object; label: string }) {
  const [tree] = useKeptHeight("tree", true)
  return (
    <div ref={tree} className="max-h-[60vh] overflow-auto rounded-md bg-surface p-3">
      <JsonView data={data} style={style} shouldExpandNode={shouldExpand} clickToExpandNode aria-label={label} />
    </div>
  )
}
