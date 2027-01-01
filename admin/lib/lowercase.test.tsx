import { expect, test } from "bun:test"
import { isValidElement, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { TextField } from "@/components/fields"

/** The first change handler under `node`. */
function changeOf(node: ReactNode): ((event: unknown) => void) | undefined {
  if (!isValidElement(node)) return
  const props = node.props as { onChange?: (event: unknown) => void; children?: ReactNode }
  return props.onChange ?? changeOf(props.children)
}

test("a lowercase field takes capitals as lowercase, any other keeps them", () => {
  const got: string[] = []
  for (const lowercase of [true, false]) {
    let change: ReturnType<typeof changeOf>
    function Probe() {
      change = changeOf(TextField({ label: "ID", value: "", lowercase, onChange: (value) => got.push(value) }))
      return null
    }
    renderToStaticMarkup(<Probe />)
    change!({ target: { value: "EU-West", selectionEnd: 7, setSelectionRange: () => {} } })
  }
  expect(got).toEqual(["eu-west", "EU-West"])
})
