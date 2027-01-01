import { expect, test } from "bun:test"
import { renderToString } from "react-dom/server"
import { PageTabs } from "@/components/page-tabs"

test("before the first paint a count still loading is as wide as the last one", () => {
  const html = renderToString(
    <PageTabs id="tunnels" label="Tunnels" value="live" tabs={[{ id: "live", title: "Live", count: undefined }]} />,
  )
  const key = /data-last-count="([^"]+)"/.exec(html)![1]
  const script = /<script>([\s\S]*?)<\/script>/.exec(html)![1]
  const place = { dataset: { lastCount: key }, textContent: "0" }
  const parentNode = { querySelectorAll: () => [place], querySelector: () => null }
  const kept: Record<string, string> = { "pb-rows:acme/tunnels&&&&&:tab-tunnels-live": "1234" }
  new Function("document", "localStorage", "location", script)(
    { currentScript: { parentNode }, cookie: "pb-workspace=acme", fonts: { ready: Promise.resolve() } },
    { getItem: (name: string) => kept[name] ?? null },
    { search: "?page=2", pathname: "/tunnels" },
  )
  expect(place.textContent).toBe("1,234")
})
