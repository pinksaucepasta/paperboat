import { describe, expect, test } from "bun:test"
import {
  dropPane,
  dropSide,
  dropTab,
  equalPair,
  insertPanes,
  movePane,
  moveTab,
  paneToTab,
  takePane,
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

describe("moving and dropping", () => {
  const tab = (key: string, tree: Tree) => ({ key, tree, pane: paneIds(tree)[0] })
  const row = (...ids: string[]) =>
    ids.slice(1).reduce((tree, id, i) => splitPane(tree, ids[i], "row", id), leaf(ids[0]))
  const open = { tabs: [tab("1", leaf("a")), tab("2", row("b", "c")), tab("3", leaf("d"))], active: "1" }
  const keys = (state: typeof open) => state.tabs.map((one) => `${one.key}:${paneIds(one.tree).join("")}`).join(" ")

  test("a drop goes to the nearest edge", () => {
    expect(dropSide(10, 100, 200, 200)).toBe("left")
    expect(dropSide(190, 100, 200, 200)).toBe("right")
    expect(dropSide(100, 10, 200, 200)).toBe("up")
    expect(dropSide(100, 190, 200, 200)).toBe("down")
  })

  test("panes go before or after, and a subtree of the same direction joins the split", () => {
    expect(insertPanes(leaf("a"), "a", "left", leaf("b"))).toEqual({
      direction: "row",
      children: [leaf("b"), leaf("a")],
      sizes: [50, 50],
    })
    expect(insertPanes(leaf("a"), "a", "up", leaf("b"))).toMatchObject({ direction: "column" })
    expect(insertPanes(leaf("a"), "a", "right", row("b", "c"))).toMatchObject({
      direction: "row",
      sizes: [50, 25, 25],
    })
  })

  test("a pane moves to another edge; a move that changes nothing keeps the sizes", () => {
    const uneven: Tree = { direction: "row", children: [leaf("a"), leaf("b")], sizes: [70, 30] }
    expect(movePane(uneven, "b", "a", "right")).toBe(uneven)
    expect(movePane(uneven, "a", "a", "down")).toBe(uneven)
    expect(movePane(uneven, "b", "a", "left")).toMatchObject({ children: [leaf("b"), leaf("a")] })
    expect(movePane(uneven, "b", "a", "down")).toMatchObject({ direction: "column", children: [leaf("a"), leaf("b")] })
  })

  test("a tab dropped on a pane joins that tab with its arrangement, and that tab is shown", () => {
    const joined = dropTab(open, "2", "a", "down")
    expect(keys(joined)).toBe("1:abc 3:d")
    expect(joined.active).toBe("1")
    expect(joined.tabs[0]).toMatchObject({ pane: "b", tree: { direction: "column" } })
    expect(dropTab(open, "2", "c", "left")).toBe(open)
  })

  test("a pane dropped on another tab's pane leaves its tab, which goes with its last pane", () => {
    expect(keys(dropPane(open, "b", "a", "right"))).toBe("1:ab 2:c 3:d")
    expect(keys(dropPane(open, "a", "d", "left"))).toBe("2:bc 3:ad")
    expect(dropPane(open, "a", "d", "left").active).toBe("3")
    expect(keys(dropPane(open, "c", "b", "left"))).toBe("1:a 2:cb 3:d")
    expect(dropPane(open, "a", "a", "left")).toBe(open)
  })

  test("tabs reorder", () => {
    expect(keys(moveTab(open, "1", 3))).toBe("2:bc 3:d 1:a")
    expect(keys(moveTab(open, "3", 0))).toBe("3:d 1:a 2:bc")
    expect(keys(moveTab(open, "1", 2))).toBe("2:bc 1:a 3:d")
    expect(moveTab(open, "2", 2)).toBe(open)
    expect(moveTab(open, "2", 1)).toBe(open)
  })

  test("a pane gets a tab of its own, after its tab or where it is dropped", () => {
    expect(keys(paneToTab(open, "b", "4"))).toBe("1:a 2:c 4:b 3:d")
    expect(keys(paneToTab(open, "c", "4", 0))).toBe("4:c 1:a 2:b 3:d")
    expect(paneToTab(open, "c", "4").active).toBe("4")
    // Alone in its tab already: only a place in the strip moves it.
    expect(paneToTab(open, "a", "4")).toBe(open)
    expect(keys(paneToTab(open, "a", "4", 3))).toBe("2:bc 3:d 1:a")
    expect(takePane(open, "a").active).toBe("2")
  })
})
