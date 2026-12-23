import { expect, test } from "bun:test"
import { installCommand, installUrlFrom, nameTakenProblem } from "@/lib/enrollment"

const url = "https://get.example.test"

test("the install address comes from the server's bootstrap command", () => {
  expect(installUrlFrom("curl -fsSL https://get.example.test | sh")).toBe(url)
  expect(installUrlFrom(undefined)).toBeUndefined()
})

test("one address for both shells, with the token in the installer's environment", () => {
  expect(installCommand(url, "posix")).toBe("curl -fsSL https://get.example.test | sh")
  expect(installCommand(url, "powershell")).toBe("irm https://get.example.test | iex")
  expect(installCommand(url, "posix", "TOKEN", "studio")).toBe("curl -fsSL https://get.example.test | PB_TOKEN='TOKEN' PB_NAME='studio' sh")
  expect(installCommand(url, "powershell", "TOKEN")).toBe("$env:PB_TOKEN='TOKEN'; irm https://get.example.test | iex")
  // A name without a token has nothing to attach to, and the token never goes in the address.
  expect(installCommand(url, "posix", undefined, "studio")).toBe("curl -fsSL https://get.example.test | sh")
  expect(installCommand(url, "posix", "TOKEN")).not.toContain("?p=")
})

test("the line carries the server's release version, and nothing that is not one", () => {
  expect(installCommand(url, "posix", "TOKEN", undefined, "2026.12.23.3")).toBe(
    "curl -fsSL https://get.example.test | PB_VERSION='2026.12.23.3' PB_TOKEN='TOKEN' sh",
  )
  expect(installCommand(url, "powershell", undefined, undefined, "2026.12.23.3")).toBe(
    "$env:PB_VERSION='2026.12.23.3'; irm https://get.example.test | iex",
  )
  for (const hostile of ["2026.12.23.3'; id #", "2026.12.23.3\n", "dev-abc"])
    expect(installCommand(url, "posix", "TOKEN", undefined, hostile)).not.toContain("PB_VERSION")
})

test("a name another machine in the workspace has is refused, ignoring case and spaces", () => {
  const machines = [{ alias: "Studio" }, { alias: "laptop" }]
  expect(nameTakenProblem("studio", machines, "Personal")).toBe(
    "A machine named studio already exists in Personal. Choose another name.",
  )
  expect(nameTakenProblem(" LAPTOP ", machines, "Personal")).toContain("laptop already exists")
  expect(nameTakenProblem("desk", machines, "Personal")).toBeUndefined()
  expect(nameTakenProblem("", machines, "Personal")).toBeUndefined()
  expect(nameTakenProblem("studio", undefined, "Personal")).toBeUndefined()
})

test("switching workspace re-evaluates the name against that workspace's machines", () => {
  const personal = [{ alias: "studio" }]
  const team = [{ alias: "build" }]
  expect(nameTakenProblem("studio", personal, "Personal")).toBeDefined()
  expect(nameTakenProblem("studio", team, "Acme")).toBeUndefined()
  expect(nameTakenProblem("build", team, "Acme")).toContain("already exists in Acme")
})

test("a taken name offers no command; a free one does", () => {
  const offered = (name: string) =>
    nameTakenProblem(name, [{ alias: "studio" }], "Personal") ? undefined : installCommand(url, "posix", "TOKEN", name)
  expect(offered("studio")).toBeUndefined()
  expect(offered("desk")).toContain("PB_NAME='desk'")
})
