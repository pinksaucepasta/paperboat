import { expect, test } from "bun:test"
import { renderToString } from "react-dom/server"
import { ShellRowCount } from "@/components/shell-scripts"

test("a page's own HTML shows no more placeholder rows than the list had, and removes none", () => {
  const script = /<script>([\s\S]*?)<\/script>/.exec(renderToString(<ShellRowCount list="machines" />))![1]
  const shown = (kept: string | null) => {
    const rows = Array.from({ length: 6 }, () => ({ hidden: false, querySelectorAll: () => [] }))
    new Function("document", "localStorage", "location", script)(
      { currentScript: { parentNode: { rows, parentNode: { querySelector: () => null } } }, cookie: "" },
      { getItem: () => kept },
      { search: "", pathname: "/files" },
    )
    expect(rows.length).toBe(6)
    return rows.filter(({ hidden }) => !hidden).length
  }
  expect([shown("4"), shown(null), shown("0"), shown("9")]).toEqual([4, 6, 0, 6])
})
