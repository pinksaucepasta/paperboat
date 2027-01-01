import { expect, test } from "bun:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { renderToString } from "react-dom/server"
import { KeptPlaceholders } from "@/components/kept"

const html = renderToString(
  <QueryClientProvider client={new QueryClient()}>
    <KeptPlaceholders name="edges:{machine}" first={2} none="none">
      <i>tile</i>
    </KeptPlaceholders>
  </QueryClientProvider>,
)
const script = /<script>([\s\S]*?)<\/script>/.exec(html)![1]
/** What shows once the page's script has run, for a machine that had `kept` regions. */
function shown(kept: string | null) {
  const children = [...html.matchAll(/<div class="contents"([^>]*)><i>/g)].map(([, attributes]) => ({
    hidden: attributes.includes("hidden"),
  }))
  const none = { hidden: /^<div class="contents" hidden=""/.test(html) }
  const box = { hidden: false, children, previousElementSibling: none }
  new Function("document", "localStorage", "location", script)(
    { currentScript: { previousElementSibling: box }, cookie: "" },
    { getItem: (name: string) => (name === "pb-rows:edges:m1" ? kept : null) },
    { search: "", pathname: "/machines/m1" },
  )
  return { none: !none.hidden, placeholders: box.hidden ? 0 : children.filter(({ hidden }) => !hidden).length }
}

test("the server's HTML shows as many placeholders as there were, and its text line where there were none", () => {
  expect(shown(null)).toEqual({ none: false, placeholders: 2 })
  expect(shown("0")).toEqual({ none: true, placeholders: 0 })
  expect(shown("1")).toEqual({ none: false, placeholders: 1 })
  expect(shown("5")).toEqual({ none: false, placeholders: 5 })
  expect(shown("40")).toEqual({ none: false, placeholders: 12 })
})
