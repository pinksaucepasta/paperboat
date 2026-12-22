/** The Machines page's tabs (`?tab=`; Machines, the default, has no parameter). */
export type MachineTab = "direct" | "recipes"

export const parseMachineTab = (value: string | null | undefined): MachineTab => (value === "recipes" ? "recipes" : "direct")

/** A tab's first page, as far as the tab rule needs it. */
type TabCount = { total: number | undefined; isError: boolean }

/**
 * The tabs to show, in order. A user who never used recipes sees no Recipe machines tab, unless a search or filter is on,
 * the tab is the one selected, or its list failed to load.
 */
export function shownTabs(selected: MachineTab, searching: boolean, recipes: TabCount): MachineTab[] {
  const shown = selected === "recipes" || searching || recipes.isError || (recipes.total ?? 0) > 0
  return ["direct", ...(shown ? (["recipes"] as const) : [])]
}
