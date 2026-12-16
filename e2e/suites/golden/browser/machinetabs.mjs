// The console's machine list has up to three tabs: "Machines" (machines added directly, the default), "Recipe machines"
// (`?tab=recipes`) and "Apps" (`?tab=apps`: phones and TVs signed in with the app); hooks data-machine-tab="recipes"|"apps"
// with data-count. The two extra tabs show once they have an item or a search is on. Pure: no page, no network.

// Where a machine of this kind is listed: a recipe-installed machine only under the Recipe machines tab.
export const machineListUrl = (origin, recipe) => `${origin}/${recipe ? "?tab=recipes" : ""}`

const extra = [
  { tab: "recipes", label: "Recipe machines", of: "recipe machine" },
  { tab: "apps", label: "Apps", of: "app" },
]

// tabs: [{tab, count}] read from the page's [data-machine-tab] buttons (count: the data-count text or null).
// want: {recipes, apps: how many of each the page's search leaves, filtered: a search is on}. Returns the problems.
export const judgeTabs = (tabs, { recipes, apps = 0, filtered = false }) => {
  const counts = { recipes, apps }
  const wanted = extra.filter(({ tab }) => filtered || counts[tab] > 0)
  if (!wanted.length) {
    return tabs.length ? [`the tabs are shown with no recipe machine, no app and no search: ${JSON.stringify(tabs)}`] : []
  }
  const problems = []
  for (const { tab, label } of extra) {
    const shown = tabs.find((t) => t.tab === tab)
    if (!wanted.some((w) => w.tab === tab)) {
      if (shown) problems.push(`the ${label} tab is shown with none and no search: ${JSON.stringify(tabs)}`)
    } else if (!shown) problems.push(`no ${label} tab, wanted one with ${counts[tab]}: ${JSON.stringify(tabs)}`)
    else if (String(shown.count) !== String(counts[tab])) problems.push(`the ${label} tab counts ${shown.count}, wanted ${counts[tab]}`)
  }
  return problems
}
