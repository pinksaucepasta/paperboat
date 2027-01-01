import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { RelayList } from "@/components/machine-overview"

test("only the relay region the machine is connected to says so, with or without a time", () => {
  const rows = renderToStaticMarkup(
    <RelayList
      relays={[
        { id: "a", name: "Near", latency_ms: 12 },
        { id: "b", name: "Home", connected: true },
      ]}
    />,
  ).split("<li")
  expect(rows[1]).toContain("Near")
  expect(rows[1]).not.toContain("Connected")
  expect(rows[2]).toContain("Connected")
  expect(rows[2]).toContain("Not measured yet")
})
