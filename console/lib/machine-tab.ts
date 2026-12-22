/** The Machines page's tabs (`?tab=`; Devices, the default, has no parameter). */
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
  return { q: (own && params.get("q")) || "", page: (own && Number(params.get("page"))) || 1, tab, search: params.toString() }
}

/** A tab's first page, as far as the tab rule needs it. */
type TabCount = { total: number | undefined; isError: boolean }

/**
 * The tabs to show, in order. A user who never used recipes sees no Recipe machines tab, unless a search or filter is on,
 * the tab is the one selected, or its list failed to load. (Phones and TVs signed in with the app are rows of the
 * Devices tab itself.) Services always shows: its empty state says what a service is.
 */
export function shownTabs(selected: MachineTab, searching: boolean, recipes: TabCount): MachineTab[] {
  const shown = selected === "recipes" || searching || recipes.isError || (recipes.total ?? 0) > 0
  return ["direct", ...(shown ? (["recipes"] as const) : []), "services"]
}
