/** The Machines page's tabs (`?tab=`; Machines, the default, has no parameter). */
export type MachineTab = "direct" | "recipes" | "services"

export const parseMachineTab = (value: string | null | undefined): MachineTab =>
  value === "recipes" || value === "services" ? value : "direct"

/**
 * The page's address as it was when the page was last shown or opened: `?tab=`, `?page=` and `?q=`. On the Services tab
 * the page and search are that list's own, read from `search` (the whole query string).
 */
export type MachineUrl = { q: string; page: number; tab: MachineTab; search: string }

export function machineUrl(search: string): MachineUrl {
  const params = new URLSearchParams(search)
  const tab = parseMachineTab(params.get("tab"))
  const own = tab !== "services"
  return {
    q: (own && params.get("q")) || "",
    page: (own && Number(params.get("page"))) || 1,
    tab,
    search: params.toString(),
  }
}

/**
 * The tabs to show, in order. A user who never used recipes sees no From recipes tab, unless a search or filter is on or
 * the tab is the one selected. `recipes`: how many there are, or were the last time. Services always shows: its empty state says what a service is.
 */
export function shownTabs(selected: MachineTab, searching: boolean, recipes: number | undefined): MachineTab[] {
  const shown = selected === "recipes" || searching || (recipes ?? 0) > 0
  return ["direct", ...(shown ? (["recipes"] as const) : []), "services"]
}
