import { expect, test } from "bun:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderToString } from "react-dom/server"
import { ShellRowCount } from "@/components/shell-scripts"
import { ShellScope } from "@/lib/use-shell-state"

test("the first HTML keeps a second line only on the rows that had one", () => {
  const html = renderToString(
    <QueryClientProvider client={new QueryClient()}>
      <ShellScope>
        <ShellRowCount list="terminals" />
      </ShellScope>
    </QueryClientProvider>,
  )
  const script = /<script>([\s\S]*?)<\/script>/.exec(html)![1]
  type Row = { two: boolean; remove(): void; cloneNode(): Row; querySelectorAll(): unknown[] }
  const rows: Row[] = []
  const row = (): Row => ({
    two: true,
    remove: () => void rows.pop(),
    cloneNode: row,
    querySelectorAll() {
      return [{ dataset: { line: "lines" }, remove: () => (this.two = false) }]
    },
  })
  rows.push(row())
  const kept: Record<string, string> = { "pb-rows:terminals": "4", "pb-rows:lines": String(0b0101) }
  new Function("document", "localStorage", "location", script)(
    { currentScript: { parentNode: { rows, insertBefore: (next: Row) => rows.push(next) } }, cookie: "" },
    { getItem: (name: string) => kept[name] ?? null },
    { search: "", pathname: "/terminals" },
  )
  expect(rows.map(({ two }) => two)).toEqual([true, false, true, false])
})
