// The console's machine list has two tabs: "Machines" (machines added directly, the default) and "Recipe machines"
// (`?tab=recipes`, hook data-machine-tab="recipes" with data-count). Pure: no page, no network.

// Where a machine of this kind is listed: a recipe-installed machine only under the Recipe machines tab.
export const machineListUrl = (origin, recipe) => `${origin}/${recipe ? "?tab=recipes" : ""}`

// tabs: [{tab, count}] read from the page's [data-machine-tab] buttons (count: the data-count text or null).
// want: {recipes: the number of recipe machines, filtered: a search or filter is on}. Returns the problems.
export const judgeTabs = (tabs, { recipes, filtered = false }) => {
  const shown = tabs.find(({ tab }) => tab === "recipes")
  if (recipes === 0 && !filtered) return shown || tabs.length ? [`the tabs are shown with no recipe machine and no search: ${JSON.stringify(tabs)}`] : []
  if (!shown) return [`no Recipe machines tab, wanted one with ${recipes} machines: ${JSON.stringify(tabs)}`]
  return String(shown.count) === String(recipes) ? [] : [`the Recipe machines tab counts ${shown.count}, wanted ${recipes}`]
}
