import { describe, expect, test } from "bun:test"
import { parseMachineTab, shownTabs } from "@/lib/machine-tab"

const none = { total: 0, isError: false }

describe("machine page tabs", () => {
  test("?tab= picks a tab; anything else is Machines", () => {
    expect(["recipes", "apps", "direct", "other", "", null, undefined].map(parseMachineTab)).toEqual([
      "recipes",
      "apps",
      "direct",
      "direct",
      "direct",
      "direct",
      "direct",
    ])
  })

  test("recipe and app tabs stay hidden for an account that never used them", () => {
    expect(shownTabs("direct", false, false, none, none)).toEqual(["direct"])
    const unknown = { total: undefined, isError: false }
    expect(shownTabs("direct", false, false, unknown, unknown)).toEqual(["direct"])
  })

  test("a tab shows once it has a row, is selected, failed to load, or a search is on; each apart from the other", () => {
    expect(shownTabs("direct", false, false, none, { total: 2, isError: false })).toEqual(["direct", "apps"])
    expect(shownTabs("direct", false, false, { total: 1, isError: false }, none)).toEqual(["direct", "recipes"])
    expect(shownTabs("apps", false, false, none, none)).toEqual(["direct", "apps"])
    expect(shownTabs("recipes", false, false, none, none)).toEqual(["direct", "recipes"])
    expect(shownTabs("direct", false, false, none, { total: undefined, isError: true })).toEqual(["direct", "apps"])
    expect(shownTabs("direct", true, true, none, none)).toEqual(["direct", "recipes", "apps"])
  })

  test("filters alone (state:online) are a search for recipes, not for apps, which ignore them", () => {
    expect(shownTabs("direct", true, false, none, none)).toEqual(["direct", "recipes"])
  })

  test("a team workspace has no apps tab, whatever else holds", () => {
    expect(shownTabs("direct", true, true, none, undefined)).toEqual(["direct", "recipes"])
    expect(shownTabs("apps", true, true, { total: 1, isError: false }, undefined)).toEqual(["direct", "recipes"])
  })
})
