import { describe, expect, test } from "bun:test"
import {
  equalPair,
  neighbour,
  paneIds,
  paneShortcut,
  parseLayout,
  removePane,
  splitPane,
  storedLayout,
  withSizes,
  type Tree,
} from "./panes"

const leaf = (pane: string): Tree => ({ pane })
/** a | (b over c) */
const three = splitPane(splitPane(leaf("a"), "a", "row", "b"), "b", "column", "c")

describe("the tree", () => {
  test("a split takes half of the pane's room, and one of the same direction stays one level", () => {
    const two = splitPane(leaf("a"), "a", "row", "b")
    expect(two).toEqual({ direction: "row", children: [leaf("a"), leaf("b")], sizes: [50, 50] })
    expect(splitPane(two, "b", "row", "c")).toEqual({
      direction: "row",
      children: [leaf("a"), leaf("b"), leaf("c")],
      sizes: [50, 25, 25],
    })
    expect(three).toEqual({
      direction: "row",
      children: [leaf("a"), { direction: "column", children: [leaf("b"), leaf("c")], sizes: [50, 50] }],
      sizes: [50, 50],
    })
  })

  test("a closed pane's neighbour takes its room, and a single child is no split", () => {
    expect(removePane(leaf("a"), "a")).toBeUndefined()
    expect(removePane(three, "a")).toEqual({ direction: "column", children: [leaf("b"), leaf("c")], sizes: [50, 50] })
    expect(removePane(three, "c")).toEqual({ direction: "row", children: [leaf("a"), leaf("b")], sizes: [50, 50] })
    const row = splitPane(splitPane(leaf("a"), "a", "row", "b"), "b", "row", "c")
    expect(removePane(row, "b")).toEqual({ direction: "row", children: [leaf("a"), leaf("c")], sizes: [75, 25] })
  })

  test("collapsing a split merges what is left into a parent of its direction", () => {
    // a | (b over (c | d)) without b: c and d join the row.
    const nested = splitPane(three, "c", "row", "d")
    expect(removePane(nested, "b")).toEqual({
      direction: "row",
      children: [leaf("a"), leaf("c"), leaf("d")],
      sizes: [50, 25, 25],
    })
  })

  test("moving goes by where the panes are", () => {
    expect(neighbour(three, "a", "right")).toBe("b")
    expect(neighbour(three, "b", "down")).toBe("c")
    expect(neighbour(three, "c", "left")).toBe("a")
    expect(neighbour(three, "c", "up")).toBe("b")
    expect(neighbour(three, "a", "left")).toBeUndefined()
    expect(neighbour(three, "a", "up")).toBeUndefined()
    // The one sharing the most of the edge.
    expect(neighbour(withSizes(three, [1], [20, 80]), "a", "right")).toBe("c")
  })

  test("sizes: a drag sets one split's, a double click evens the two beside the divider", () => {
    expect(withSizes(three, [1], [30, 70])).toMatchObject({ children: [{ pane: "a" }, { sizes: [30, 70] }] })
    expect(withSizes(three, [], [1, 2, 3])).toEqual(three)
    expect(equalPair([60, 30, 10], 0)).toEqual([45, 45, 10])
  })
})

describe("shortcuts", () => {
  const press = (key: string, held: string, mac: boolean, code = "") =>
    paneShortcut(
      {
        key,
        code,
        metaKey: held.includes("meta"),
        ctrlKey: held.includes("ctrl"),
        shiftKey: held.includes("shift"),
        altKey: held.includes("alt"),
      },
      mac,
    )
  test("are Ghostty's", () => {
    expect(press("d", "meta", true)).toEqual({ split: "row" })
    expect(press("D", "meta shift", true)).toEqual({ split: "column" })
    expect(press("ArrowLeft", "meta alt", true)).toEqual({ move: "left" })
    expect(press("Enter", "meta shift", true)).toEqual({ zoom: true })
    expect(press("O", "ctrl shift", false)).toEqual({ split: "row" })
    expect(press("E", "ctrl shift", false)).toEqual({ split: "column" })
    expect(press("ArrowDown", "ctrl alt", false)).toEqual({ move: "down" })
    expect(press("Enter", "ctrl shift", false)).toEqual({ zoom: true })
    expect(press("щ", "ctrl shift", false, "KeyO")).toEqual({ split: "row" })
  })
  test("leave the shell its own keys", () => {
    expect(press("d", "ctrl", false)).toBeUndefined()
    expect(press("d", "ctrl", true)).toBeUndefined()
    expect(press("e", "ctrl", false)).toBeUndefined()
    expect(press("Enter", "ctrl", false)).toBeUndefined()
    expect(press("ArrowLeft", "ctrl", false)).toBeUndefined()
    expect(press("o", "meta shift", false)).toBeUndefined()
  })
})

describe("the remembered layout", () => {
  const stored = {
    tabs: [
      { tree: three, pane: "c" },
      { tree: leaf("d"), pane: "d" },
    ],
    active: 1,
  }

  test("reads back what was written, without panes still being started", () => {
    expect(parseLayout(JSON.stringify(storedLayout(stored.tabs, 1, (pane) => pane)))).toEqual(stored)
    const waiting = storedLayout(stored.tabs, 1, (pane) => (pane === "c" || pane === "d" ? "" : `term_${pane}`))
    expect(waiting).toEqual({
      tabs: [
        { tree: { direction: "row", children: [leaf("term_a"), leaf("term_b")], sizes: [50, 50] }, pane: "term_a" },
      ],
      active: 0,
    })
    expect(storedLayout(stored.tabs, 0, () => "")).toBeUndefined()
  })

  test("bad data is no layout", () => {
    const tab = (tree: unknown) => JSON.stringify({ tabs: [{ tree, pane: "a" }], active: 0 })
    const split = (sizes: unknown, children: unknown = [leaf("a"), leaf("b")], direction = "row") => ({
      direction,
      children,
      sizes,
    })
    let deep: unknown = leaf("z")
    for (let n = 0; n < 40; n++) deep = split([50, 50], [deep, leaf(`p${n}`)], n % 2 ? "row" : "column")
    for (const raw of [
      null,
      "",
      "{",
      "null",
      "[]",
      '"x"',
      "{}",
      '{"tabs":{}}',
      '{"tabs":[]}',
      '{"tabs":[null]}',
      tab(null),
      tab({ pane: 1 }),
      tab({ pane: "../../etc" }),
      tab({ pane: "x".repeat(200) }),
      tab(split([50, 50], [leaf("a"), leaf("a")])),
      tab(split([50])),
      tab(split([50, -50])),
      tab(split([50, "50"])),
      tab(split([50, null])),
      tab(split([50, 500])),
      tab(split([100], [leaf("a")])),
      tab(split([50, 50], "ab")),
      tab(split([50, 50], [leaf("a"), {}])),
      tab(split([50, 50], undefined, "diagonal")),
      tab(deep),
      JSON.stringify({ tabs: [{ tree: leaf("a") }], active: 0, padding: "x".repeat(50_000) }),
      JSON.stringify({ tabs: [{ tree: leaf("a") }, { tree: leaf("a") }], active: 0 }),
    ])
      expect(parseLayout(raw)).toBeUndefined()
  })

  test("what only points somewhere wrong is put right, and unknown fields are dropped", () => {
    const parsed = parseLayout(
      JSON.stringify({ tabs: [{ tree: { pane: "a", ticket: "secret" }, pane: "zz" }], active: 9, extra: 1 }),
    )
    expect(parsed).toEqual({ tabs: [{ tree: leaf("a"), pane: "a" }], active: 0 })
    const scaled = parseLayout(
      JSON.stringify({ tabs: [{ tree: { direction: "row", children: [leaf("a"), leaf("b")], sizes: [30, 30] } }] }),
    )
    expect(scaled && paneIds(scaled.tabs[0].tree)).toEqual(["a", "b"])
    expect(scaled?.tabs[0].tree).toMatchObject({ sizes: [50, 50] })
  })
})
