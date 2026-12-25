import { describe, expect, test } from "bun:test"
import { machineUrl, parseMachineTab, shownTabs } from "@/lib/machine-tab"

describe("machine page tabs", () => {
  test("?tab= picks the recipe or services tab; anything else is Machines", () => {
    expect(["recipes", "services", "direct", "other", "", null, undefined].map(parseMachineTab)).toEqual([
      "recipes",
      "services",
      "direct",
      "direct",
      "direct",
      "direct",
      "direct",
    ])
  })

  test("the recipe tab stays hidden for an account that never used recipes; Services always shows", () => {
    expect(shownTabs("direct", false, 0)).toEqual(["direct", "services"])
    expect(shownTabs("direct", false, undefined)).toEqual(["direct", "services"])
  })

  test("it shows once it has a row, is selected, or a search or filter is on", () => {
    expect(shownTabs("direct", false, 1)).toEqual(["direct", "recipes", "services"])
    expect(shownTabs("recipes", false, 0)).toEqual(["direct", "recipes", "services"])
    expect(shownTabs("direct", true, 0)).toEqual(["direct", "recipes", "services"])
  })

  test("a search and page in the address belong to the machines, or on the Services tab to the services", () => {
    expect(machineUrl("?q=tag%3Aprod&page=2")).toEqual({
      q: "tag:prod",
      page: 2,
      tab: "direct",
      search: "q=tag%3Aprod&page=2",
    })
    expect(machineUrl("?tab=services&q=nas&page=2")).toEqual({
      q: "",
      page: 1,
      tab: "services",
      search: "tab=services&q=nas&page=2",
    })
  })
})
