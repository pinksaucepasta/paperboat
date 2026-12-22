// The console's machine list has up to two tabs: "Machines" (machines added directly and phones, the default) and "From
// recipes" (`?tab=recipes`); hook data-machine-tab="recipes" with data-count. The second shows once it has a machine or a
// search is on. Pure: no page, no network.

// Where a machine of this kind is listed: one set up by a recipe only under the From recipes tab.
export const machineListUrl = (origin, recipe) => `${origin}/${recipe ? "?tab=recipes" : ""}`

// tabs: [{tab, count}] read from the page's [data-machine-tab] buttons (count: the data-count text or null).
// want: {recipes: how many the page's search leaves, filtered: a search is on}. Returns the problems.
export const judgeTabs = (tabs, { recipes, filtered = false }) => {
  if (!filtered && !recipes) return tabs.length ? [`the tabs are shown with no machine from a recipe and no search: ${JSON.stringify(tabs)}`] : []
  const shown = tabs.find((t) => t.tab === "recipes")
  if (!shown) return [`no From recipes tab, wanted one with ${recipes}: ${JSON.stringify(tabs)}`]
  return String(shown.count) === String(recipes) ? [] : [`the From recipes tab counts ${shown.count}, wanted ${recipes}`]
}
