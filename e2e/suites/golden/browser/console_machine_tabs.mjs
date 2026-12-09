// G-35: the console's machine list keeps recipe machines under their own tab. args {recipes: how many the account has,
// id?: the recipe machine's id, name?}. With none and no search the tab is hidden (a search shows it, counting 0); with
// some the "Recipe machines" tab shows its count, the default "Machines" tab does not list the machine and the tab does.
import { check, drive, see, until } from "./lib.mjs"
import { judgeTabs, machineListUrl } from "./machinetabs.mjs"

await drive(async (h) => {
  const page = await h.page()
  const { recipes, id, name } = h.args
  const tabs = () =>
    page.$$eval("[data-machine-tab]", (all) => all.map((e) => ({ tab: e.getAttribute("data-machine-tab"), count: e.getAttribute("data-count") })))
  const rowOf = (machine) => page.locator("section#machines-table tr").filter({ has: page.locator(`a[href="/machines/${machine}"]`) })
  // the tabs depend on the recipe list's own answer: judge nothing before it arrived
  const recipeList = page.waitForResponse((r) => r.url().includes("/api/v1/machines") && r.url().includes("source=recipe"), { timeout: 60000 })

  h.step("open the machine list (default tab)")
  await page.goto(machineListUrl(h.origin, false))
  await see(page, page.locator('section#machines-table a[href^="/machines/"]'), "a machine row of the account", 60000)
  await recipeList
  const problems = async (want) => judgeTabs(await tabs(), want).join("; ")
  await until(async () => (await problems({ recipes })) === "", 30000, `the Recipe machines tab with ${recipes} machines (hidden for 0, no search)`)
  await h.shot(page, "machine-tabs-default")

  if (recipes === 0) {
    h.step("a search shows the Recipe machines tab, counting 0")
    await page.getByPlaceholder("Search machines").fill("no-such-machine-zz")
    await until(async () => (await problems({ recipes: 0, filtered: true })) === "", 30000, "the Recipe machines tab, with count 0, while a search is on")
  } else {
    h.step(`the default Machines tab does not list ${name}`)
    check((await rowOf(id).count()) === 0, `${name} is listed under the default Machines tab`)
    h.step(`the Recipe machines tab lists ${name}`)
    await page.locator('[data-machine-tab="recipes"]').click()
    await see(page, rowOf(id), `the row of ${name} under the Recipe machines tab`, 60000)
    check(new URL(page.url()).searchParams.get("tab") === "recipes", `the address is ${page.url()}, not ?tab=recipes`)
    await h.shot(page, "machine-tabs-recipes")
  }
  h.noServerErrors("the machine list tabs")
  return { tabs: await tabs() }
})
