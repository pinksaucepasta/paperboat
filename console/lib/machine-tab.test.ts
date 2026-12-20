import { describe, expect, test } from "bun:test"
import { parseMachineTab, shownTabs } from "@/lib/machine-tab"

const none = { total: 0, isError: false }

describe("machine page tabs", () => {
  test("?tab=recipes picks the recipe tab; anything else, including the old apps tab, is Devices", () => {
    expect(["recipes", "apps", "direct", "other", "", null, undefined].map(parseMachineTab)).toEqual([
      "recipes",
      "direct",
      "direct",
      "direct",
      "direct",
      "direct",
      "direct",
    ])
  })

  test("the recipe tab stays hidden for an account that never used recipes", () => {
    expect(shownTabs("direct", false, none)).toEqual(["direct"])
    expect(shownTabs("direct", false, { total: undefined, isError: false })).toEqual(["direct"])
  })

  test("it shows once it has a row, is selected, failed to load, or a search or filter is on", () => {
    expect(shownTabs("direct", false, { total: 1, isError: false })).toEqual(["direct", "recipes"])
    expect(shownTabs("recipes", false, none)).toEqual(["direct", "recipes"])
    expect(shownTabs("direct", false, { total: undefined, isError: true })).toEqual(["direct", "recipes"])
    expect(shownTabs("direct", true, none)).toEqual(["direct", "recipes"])
  })
})
