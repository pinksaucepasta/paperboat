/** The Machines page's tabs (`?tab=`; Machines, the default, has no parameter). */
export type MachineTab = "direct" | "recipes" | "apps"

export const parseMachineTab = (value: string | null | undefined): MachineTab =>
  value === "recipes" || value === "apps" ? value : "direct"

/** A tab's first page, as far as the tab rule needs it. */
type TabCount = { total: number | undefined; isError: boolean }

/**
 * The tabs to show, in order. A user who never used recipes or signed in an app sees no such tab, unless a search
 * is on, the tab is the one selected, or its list failed to load. Recipes are searched like machines (text and
 * filters: `searching`); apps by text only (`text`). `apps` is undefined where apps do not belong (a team workspace).
 */
export function shownTabs(
  selected: MachineTab,
  searching: boolean,
  text: boolean,
  recipes: TabCount,
  apps: TabCount | undefined,
): MachineTab[] {
  const shown = (tab: MachineTab, on: boolean, count: TabCount) => selected === tab || on || count.isError || (count.total ?? 0) > 0
  return [
    "direct",
    ...(shown("recipes", searching, recipes) ? (["recipes"] as const) : []),
    ...(apps && shown("apps", text, apps) ? (["apps"] as const) : []),
  ]
}
