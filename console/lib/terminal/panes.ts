/**
 * The panes of a terminal tab: a tree of splits whose leaves are terminals. Pure, so it can be tested: what a split,
 * a close and a move between panes do, the shortcuts for them, and the form a browser remembers.
 */

/** "row": side by side (split right). "column": one above the other (split down). */
export type Direction = "row" | "column"
export type Side = "left" | "right" | "up" | "down"
export type Split = {
  direction: Direction
  children: Tree[]
  /** Percent of the split, one per child. */ sizes: number[]
}
export type Tree = { pane: string } | Split

export const paneIds = (tree: Tree): string[] => ("pane" in tree ? [tree.pane] : tree.children.flatMap(paneIds))

/** One child is no split, and a split inside one of the same direction is part of it. */
function tidy({ direction, children, sizes }: Split): Tree {
  if (children.length === 1) return children[0]
  const flat = children.flatMap((child, index) =>
    "pane" in child || child.direction !== direction
      ? [{ child, size: sizes[index] }]
      : child.children.map((inner, at) => ({ child: inner, size: (sizes[index] * child.sizes[at]) / 100 })),
  )
  return { direction, children: flat.map((one) => one.child), sizes: flat.map((one) => one.size) }
}

/** `added` takes half of `pane`'s room, to its right or below it. */
export function splitPane(tree: Tree, pane: string, direction: Direction, added: string): Tree {
  if ("pane" in tree)
    return tree.pane === pane ? { direction, children: [tree, { pane: added }], sizes: [50, 50] } : tree
  return tidy({ ...tree, children: tree.children.map((child) => splitPane(child, pane, direction, added)) })
}

/** The tree without `pane`, whose room its neighbour takes; undefined when it was the only one. */
export function removePane(tree: Tree, pane: string): Tree | undefined {
  if ("pane" in tree) return tree.pane === pane ? undefined : tree
  const children = tree.children.map((child) => removePane(child, pane))
  const gone = children.indexOf(undefined)
  const sizes = [...tree.sizes]
  if (gone >= 0) {
    sizes[gone ? gone - 1 : 1] += sizes[gone]
    sizes.splice(gone, 1)
  }
  return tidy({ ...tree, children: children.filter((child) => child !== undefined), sizes })
}

type Box = { pane: string; left: number; right: number; up: number; down: number }

function boxes(tree: Tree, left = 0, up = 0, width = 100, height = 100): Box[] {
  if ("pane" in tree) return [{ pane: tree.pane, left, up, right: left + width, down: up + height }]
  let before = 0
  return tree.children.flatMap((child, index) => {
    const share = tree.sizes[index] / 100
    const inner =
      tree.direction === "row"
        ? boxes(child, left + width * before, up, width * share, height)
        : boxes(child, left, up + height * before, width, height * share)
    before += share
    return inner
  })
}

const slack = 0.01

/** The pane on that side of `pane`: the nearest, then the one sharing the most of the edge. */
export function neighbour(tree: Tree, pane: string, side: Side): string | undefined {
  const all = boxes(tree)
  const from = all.find((box) => box.pane === pane)
  if (!from) return undefined
  const across = side === "left" || side === "right"
  const found = all.flatMap((box) => {
    const gap =
      side === "left"
        ? from.left - box.right
        : side === "right"
          ? box.left - from.right
          : side === "up"
            ? from.up - box.down
            : box.up - from.down
    const shared = across
      ? Math.min(from.down, box.down) - Math.max(from.up, box.up)
      : Math.min(from.right, box.right) - Math.max(from.left, box.left)
    return box.pane !== pane && gap > -slack && shared > slack ? [{ pane: box.pane, gap, shared }] : []
  })
  return found.sort((a, b) => (Math.abs(a.gap - b.gap) > slack ? a.gap - b.gap : b.shared - a.shared))[0]?.pane
}

/** The two sides of the divider after child `index` made equal; the others keep theirs. */
export function equalPair(sizes: number[], index: number): number[] {
  const half = (sizes[index] + sizes[index + 1]) / 2
  return sizes.map((size, at) => (at === index || at === index + 1 ? half : size))
}

/** The tree with new sizes for the split reached by `path` (child indexes from the root). */
export function withSizes(tree: Tree, path: number[], sizes: number[]): Tree {
  if ("pane" in tree) return tree
  if (!path.length) return sizes.length === tree.children.length ? { ...tree, sizes } : tree
  const [head, ...rest] = path
  return {
    ...tree,
    children: tree.children.map((child, index) => (index === head ? withSizes(child, rest, sizes) : child)),
  }
}

export type PaneShortcut = { split: Direction } | { move: Side } | { zoom: true }
type Key = Pick<KeyboardEvent, "key" | "code" | "metaKey" | "ctrlKey" | "shiftKey" | "altKey">

const arrows: Record<string, Side> = { ArrowLeft: "left", ArrowRight: "right", ArrowUp: "up", ArrowDown: "down" }

/** Ghostty's keys for panes. */
export function paneShortcut(event: Key, mac: boolean): PaneShortcut | undefined {
  if (mac ? !event.metaKey || event.ctrlKey : !event.ctrlKey || event.metaKey) return undefined
  if (event.altKey) return !event.shiftKey && event.key in arrows ? { move: arrows[event.key] } : undefined
  if (event.key === "Enter") return event.shiftKey ? { zoom: true } : undefined
  // Another alphabet's letter still answers to the key's place on the keyboard.
  const letter = /^[a-z]$/i.test(event.key) ? event.key.toLowerCase() : event.code.replace(/^Key/, "").toLowerCase()
  if (mac) return letter === "d" ? { split: event.shiftKey ? "column" : "row" } : undefined
  if (!event.shiftKey) return undefined
  return letter === "o" ? { split: "row" } : letter === "e" ? { split: "column" } : undefined
}

export const shortcutNames = (mac: boolean) =>
  mac
    ? { row: "Cmd+D", column: "Cmd+Shift+D", zoom: "Cmd+Shift+Enter", move: "Cmd+Alt+arrow keys" }
    : { row: "Ctrl+Shift+O", column: "Ctrl+Shift+E", zoom: "Ctrl+Shift+Enter", move: "Ctrl+Alt+arrow keys" }

/** What a browser remembers: ids and sizes only. Leaves hold terminal ids. */
export type StoredLayout = { tabs: { tree: Tree; pane: string }[]; active: number }

const maxStored = 40_000
const maxPanes = 256
const maxDepth = 32
const isId = (value: unknown): value is string => typeof value === "string" && /^[A-Za-z0-9_-]{1,128}$/.test(value)

function parseTree(value: unknown, seen: Set<string>, depth: number): Tree | undefined {
  if (typeof value !== "object" || value === null || depth > maxDepth) return undefined
  const { pane, direction, children, sizes } = value as Record<string, unknown>
  if (pane !== undefined) {
    if (!isId(pane) || seen.has(pane) || seen.size >= maxPanes) return undefined
    seen.add(pane)
    return { pane }
  }
  if ((direction !== "row" && direction !== "column") || !Array.isArray(children) || !Array.isArray(sizes))
    return undefined
  if (children.length < 2 || children.length > maxPanes || sizes.length !== children.length) return undefined
  if (!sizes.every((size) => typeof size === "number" && Number.isFinite(size) && size > 0 && size <= 100))
    return undefined
  const total = (sizes as number[]).reduce((sum, size) => sum + size, 0)
  const parsed = children.map((child) => parseTree(child, seen, depth + 1))
  if (!parsed.every((child) => child !== undefined)) return undefined
  return tidy({ direction, children: parsed, sizes: (sizes as number[]).map((size) => (size * 100) / total) })
}

/** Anything that is not wholly a layout is no layout. */
export function parseLayout(raw: string | null): StoredLayout | undefined {
  if (!raw || raw.length > maxStored) return undefined
  let value: unknown
  try {
    value = JSON.parse(raw)
  } catch {
    return undefined
  }
  const { tabs, active } = (value ?? {}) as Record<string, unknown>
  if (!Array.isArray(tabs) || !tabs.length || tabs.length > maxPanes) return undefined
  const seen = new Set<string>()
  const parsed = tabs.map((tab: unknown) => {
    const { tree, pane } = (tab ?? {}) as Record<string, unknown>
    const whole = parseTree(tree, seen, 0)
    if (!whole) return undefined
    const ids = paneIds(whole)
    return { tree: whole, pane: ids.find((id) => id === pane) ?? ids[0] }
  })
  if (!parsed.every((tab) => tab !== undefined)) return undefined
  const shown = Number.isInteger(active) && (active as number) >= 0 && (active as number) < parsed.length
  return { tabs: parsed, active: shown ? (active as number) : 0 }
}

/** `tabs` with terminal ids for pane keys; a pane still without one (`idOf` gives "") is left out. */
export function storedLayout(
  tabs: { tree: Tree; pane: string }[],
  active: number,
  idOf: (pane: string) => string,
): StoredLayout | undefined {
  const rename = (tree: Tree): Tree =>
    "pane" in tree ? { pane: idOf(tree.pane) } : { ...tree, children: tree.children.map(rename) }
  let shown = 0
  const stored = tabs.flatMap((tab, index) => {
    const kept = paneIds(tab.tree).reduce<Tree | undefined>(
      (tree, pane) => (idOf(pane) || !tree ? tree : removePane(tree, pane)),
      tab.tree,
    )
    if (!kept || !paneIds(kept).some(idOf)) return []
    // The shown tab, or the one before it while it has nothing to remember.
    if (index <= active) shown++
    const pane = paneIds(kept).find((key) => key === tab.pane) ?? paneIds(kept)[0]
    return [{ tree: rename(kept), pane: idOf(pane) }]
  })
  return stored.length ? { tabs: stored, active: Math.max(0, shown - 1) } : undefined
}
