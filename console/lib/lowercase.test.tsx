import { expect, test } from "bun:test"
import { isValidElement, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { ServerLabelFields } from "@/components/selfhost/server-panel"
import { normalizeName } from "@/lib/enrollment"
import { cleanInput } from "@/lib/lowercase"
import { nameProblem } from "@/lib/recipes"
import { validNodeId } from "@/lib/selfhost"
import { teamIdProblem } from "@/lib/teams"

/** What cleanInput reads and writes of an input, its caret at `caret`. */
function typed(value: string, caret = value.length) {
  const input = {
    value,
    selectionEnd: caret,
    setSelectionRange(_start: number, end: number) {
      input.selectionEnd = end
    },
  }
  return input as typeof input & HTMLInputElement
}

test("capitals become lowercase and the caret stays", () => {
  const input = typed("viCtus", 3)
  expect(cleanInput(input)).toBe("victus")
  expect([input.value, input.selectionEnd]).toEqual(["victus", 3])
  // Characters the rule drops before the caret move it back by as many.
  const name = typed("Zoë's Mac", 5)
  expect(cleanInput(name, normalizeName)).toBe("zoes-mac")
  expect(name.selectionEnd).toBe(4)
})

/** The props of the first element with `id` under `node`. */
function find(node: ReactNode, id: string): Record<string, unknown> | undefined {
  if (Array.isArray(node)) return node.map((child) => find(child, id)).find(Boolean)
  if (!isValidElement(node)) return
  const props = node.props as Record<string, unknown> & { children?: ReactNode }
  return props.id === id ? props : find(props.children, id)
}

test("the node ID field takes capitals as lowercase and says why an ID is refused", () => {
  let id = ""
  const fields = { name: "", prefix: "mumbai", onName: () => {}, onId: (value: string) => (id = value) }
  const change = find(ServerLabelFields({ ...fields, id }), "server-id")?.onChange as (event: unknown) => void
  change({ target: typed("BOX-1") })
  expect(id).toBe("box-1")
  expect(renderToStaticMarkup(<ServerLabelFields {...fields} id="box-1" />)).not.toContain('role="alert"')
  expect(renderToStaticMarkup(<ServerLabelFields {...fields} id="mumbai-1" />)).toContain("already")
})

test("the reasons match the server's rules", () => {
  expect(nameProblem("victus")).toBeUndefined()
  expect(nameProblem("-a")).toBe("Start with a letter or number.")
  expect(nameProblem("a_b")).toBe("Use only letters, numbers and dashes.")
  expect(nameProblem("a".repeat(64))).toBe("Use at most 63 characters.")
  expect(teamIdProblem("acme-1")).toBeUndefined()
  expect(teamIdProblem("personal")).toContain("reserved")
  expect(teamIdProblem("acme-")).toContain("Start and end")
  expect([validNodeId("eu", "1"), validNodeId("eu", "eu-1"), validNodeId("eu", "eu")]).toEqual([true, false, false])
})
