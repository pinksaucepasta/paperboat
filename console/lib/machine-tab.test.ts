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
    expect(shownTabs("direct", false, none, none)).toEqual(["direct"])
    expect(shownTabs("direct", false, { total: undefined, isError: false }, { total: undefined, isError: false })).toEqual(["direct"])
  })

  test("a tab shows once it has a row, is selected, failed to load, or a search is on; each apart from the other", () => {
    expect(shownTabs("direct", false, none, { total: 2, isError: false })).toEqual(["direct", "apps"])
    expect(shownTabs("direct", false, { total: 1, isError: false }, none)).toEqual(["direct", "recipes"])
    expect(shownTabs("apps", false, none, none)).toEqual(["direct", "apps"])
    expect(shownTabs("recipes", false, none, none)).toEqual(["direct", "recipes"])
    expect(shownTabs("direct", false, none, { total: undefined, isError: true })).toEqual(["direct", "apps"])
    expect(shownTabs("direct", true, none, none)).toEqual(["direct", "recipes", "apps"])
  })

  test("a team workspace has no apps tab, whatever else holds", () => {
    expect(shownTabs("direct", true, none, undefined)).toEqual(["direct", "recipes"])
    expect(shownTabs("apps", true, { total: 1, isError: false }, undefined)).toEqual(["direct", "recipes"])
  })
})
